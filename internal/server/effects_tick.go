package server

import (
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Periodic Tick Schedule ---

// ShouldApplyPeriodicEffect reports whether an effect with the given ID,
// remaining duration (ticks), and amplifier (0-based) should fire its periodic
// tick effect on the current tick, matching MobEffect.shouldApplyEffectTickThisTick.
func ShouldApplyPeriodicEffect(effectID string, duration, amplifier int32) bool {
	if duration <= 0 && duration != InfiniteEffectDuration {
		return false
	}
	return shouldApplyPeriodicEffectCanonical(canonicalEffectID(effectID), duration, amplifier)
}

func shouldApplyPeriodicEffectCanonical(canonicalID string, duration, amplifier int32) bool {
	if duration <= 0 && duration != InfiniteEffectDuration {
		return false
	}
	if amplifier < 0 {
		amplifier = 0
	}
	tick := duration
	if tick < 0 {
		tick = 1
	}
	switch canonicalID {
	case EffectRegeneration:
		interval := int32(50) >> minInt32(amplifier, 30)
		if interval <= 0 {
			return true
		}
		return tick%interval == 0
	case EffectPoison:
		interval := int32(25) >> minInt32(amplifier, 30)
		if interval <= 0 {
			return true
		}
		return tick%interval == 0
	case EffectWither:
		interval := int32(40) >> minInt32(amplifier, 30)
		if interval <= 0 {
			return true
		}
		return tick%interval == 0
	case EffectHunger, EffectSaturation:
		return true
	default:
		return false
	}
}

func minInt32(a, b int32) int32 {
	if a < b {
		return a
	}
	return b
}

// TickPlayerEffects advances all active status effects on session by one game
// tick: applying regeneration, poison, wither, hunger, and saturation tick
// effects, decrementing durations, and expiring finished effects.
func (s *Server) TickPlayerEffects(session *PlayerSession) {
	if session == nil {
		return
	}
	tr := peekPlayerEffectTracker(session)
	if session.IsDead() {
		if tr != nil {
			s.ClearPlayerEffects(session)
		}
		return
	}
	if tr == nil || tr.effectCount.Load() == 0 {
		return
	}

	tr.mu.Lock()
	n := len(tr.entries)
	if n == 0 {
		tr.effectCount.Store(0)
		tr.mu.Unlock()
		return
	}

	var (
		toFireBuf  [4]StatusEffectInstance
		expiredBuf [4]string
		toFire     = toFireBuf[:0]
		expired    = expiredBuf[:0]
	)
	writeIdx := 0
	for i := 0; i < n; i++ {
		inst := tr.entries[i]
		if shouldApplyPeriodicEffectCanonical(inst.ID, inst.Duration, inst.Amplifier) {
			toFire = append(toFire, inst)
		}
		if !inst.IsInfinite() {
			inst.Duration--
			if inst.Duration <= 0 {
				if inst.ID == EffectAbsorption {
					tr.absorption = 0
				}
				expired = append(expired, inst.ID)
				continue
			}
		}
		tr.entries[writeIdx] = inst
		writeIdx++
	}
	if writeIdx < n {
		clear(tr.entries[writeIdx:n])
		tr.entries = tr.entries[:writeIdx]
		tr.effectCount.Store(int32(writeIdx))
	}
	tr.mu.Unlock()

	for _, inst := range toFire {
		s.applyPeriodicPlayerEffect(session, inst)
	}
	for _, id := range expired {
		s.sendRemoveMobEffect(session, id)
	}
}

// TickAllPlayerEffects ticks active status effects for all connected players
// and active lingering potion clouds.
func (s *Server) TickAllPlayerEffects() {
	if s == nil {
		return
	}
	bufPtr := playerSessionSlicePool.Get().(*[]*PlayerSession)
	players := (*bufPtr)[:0]
	s.playersMu.RLock()
	for _, p := range s.players {
		players = append(players, p)
	}
	s.playersMu.RUnlock()

	for _, p := range players {
		s.TickPlayerEffects(p)
	}
	clear(players)
	*bufPtr = players[:0]
	playerSessionSlicePool.Put(bufPtr)

	s.TickAllEntityEffects()
	s.TickLingeringClouds()
}

func (s *Server) applyPeriodicPlayerEffect(session *PlayerSession, inst StatusEffectInstance) {
	if session == nil || session.IsDead() {
		return
	}
	switch inst.ID {
	case EffectRegeneration:
		if s != nil {
			s.HealPlayer(session, 1.0)
		}

	case EffectPoison:
		// Vanilla PoisonMobEffect: damages by 1.0 only while health > 1.0 (never fatal).
		hp := session.Health()
		if hp > 1.0 && s != nil {
			dmg := float32(1.0)
			if hp-dmg < 1.0 {
				dmg = hp - 1.0
			}
			if dmg > 0 {
				s.DamagePlayer(session, dmg, "magic")
			}
		}

	case EffectWither:
		// Vanilla WitherMobEffect: damages by 1.0 and can kill the player.
		if s != nil {
			s.DamagePlayer(session, 1.0, "wither")
		}

	case EffectHunger:
		// Vanilla HungerMobEffect: adds 0.005f * (amplifier + 1) exhaustion per tick.
		if s != nil {
			s.AddExhaustion(session, 0.005*float32(inst.Amplifier+1))
		}

	case EffectSaturation:
		s.applySaturationEffectTick(session, inst.Amplifier, 1)
	}
}

func (s *Server) applySaturationEffectTick(session *PlayerSession, amplifier, multiplier int32) {
	if session == nil || session.IsDead() {
		return
	}
	if amplifier < 0 {
		amplifier = 0
	}
	if multiplier <= 0 {
		multiplier = 1
	}
	addFood := (amplifier + 1) * multiplier
	addSat := float32(addFood) * 2.0

	session.mu.Lock()
	food := session.foodLevel + addFood
	if food > MaxFoodLevel {
		food = MaxFoodLevel
	}
	sat := session.foodSaturation + addSat
	if sat > float32(food) {
		sat = float32(food)
	}
	changed := food != session.foodLevel || sat != session.foodSaturation
	session.foodLevel = food
	session.foodSaturation = sat
	hp := session.health
	send := session.send
	session.mu.Unlock()

	if changed && send != nil {
		_ = send(protocol.PlaySetHealth, EncodeSetHealth(hp, food, sat))
	}
}

// DamagePlayerWithEffects applies damage to session after accounting for Fire
// Resistance (immunity to fire/lava/hot_floor), Resistance (20% reduction per
// level), and Absorption hearts. Returns true if the player died.
func (s *Server) DamagePlayerWithEffects(session *PlayerSession, amount float32, cause string) bool {
	if s == nil || session == nil || amount <= 0 || session.IsDead() {
		return false
	}
	switch cause {
	case "fire", "in_fire", "on_fire", "lava", "hot_floor", "fireball":
		if session.HasFireResistance() {
			return false
		}
	case "drown", "drowning":
		if session.HasWaterBreathing() || session.HasPlayerEffect(EffectConduitPower) {
			return false
		}
	case "fall":
		if session.HasSlowFalling() {
			return false
		}
		if jb := session.JumpBoostLevel(); jb > 0 {
			amount -= float32(jb)
			if amount <= 0 {
				return false
			}
		}
	case "stalagmite":
		if session.HasSlowFalling() {
			return false
		}
	}

	if mult := session.ResistanceDamageMultiplier(cause); mult < 1.0 {
		amount *= mult
		if amount <= 0 {
			return false
		}
	}

	// Drain Absorption hearts before real health.
	tr := getPlayerEffectTracker(session)
	tr.mu.Lock()
	if tr.absorption > 0 {
		absorbed := amount
		if absorbed > tr.absorption {
			absorbed = tr.absorption
		}
		tr.absorption -= absorbed
		amount -= absorbed
		if tr.absorption <= 0 {
			tr.absorption = 0
		}
	}
	tr.mu.Unlock()

	if amount <= 0 {
		return false
	}
	return s.DamagePlayer(session, amount, cause)
}

// --- Gameplay Modifier Helpers ---

// MovementSpeedMultiplier returns session's movement speed multiplier from
// Speed (+20% per level) and Slowness (-15% per level).
func (session *PlayerSession) MovementSpeedMultiplier() float32 {
	if session == nil {
		return 1.0
	}
	mult := float32(1.0)
	if sp, ok := session.PlayerEffect(EffectSpeed); ok {
		mult *= 1.0 + 0.20*float32(sp.Amplifier+1)
	}
	if sl, ok := session.PlayerEffect(EffectSlowness); ok {
		slowFactor := 1.0 - 0.15*float32(sl.Amplifier+1)
		if slowFactor < 0 {
			slowFactor = 0
		}
		mult *= slowFactor
	}
	return mult
}

// MiningSpeedMultiplier returns session's block break speed multiplier from
// Haste (+20% per level) and Mining Fatigue (0.3^level up to level 4).
func (session *PlayerSession) MiningSpeedMultiplier() float32 {
	if session == nil {
		return 1.0
	}
	mult := float32(1.0)
	if h, ok := session.PlayerEffect(EffectHaste); ok {
		mult *= 1.0 + 0.20*float32(h.Amplifier+1)
	}
	if cp, ok := session.PlayerEffect(EffectConduitPower); ok {
		conduitMult := 1.0 + 0.20*float32(cp.Amplifier+1)
		if conduitMult > mult {
			mult = conduitMult
		}
	}
	if mf, ok := session.PlayerEffect(EffectMiningFatigue); ok {
		lvl := mf.Amplifier + 1
		if lvl > 4 {
			lvl = 4
		}
		for i := int32(0); i < lvl; i++ {
			mult *= 0.3
		}
	}
	return mult
}

// MeleeDamageBonus returns session's flat melee attack damage modifier from
// Strength (+3 per level) and Weakness (-4 per level).
func (session *PlayerSession) MeleeDamageBonus() float32 {
	if session == nil {
		return 0
	}
	var bonus float32
	if st, ok := session.PlayerEffect(EffectStrength); ok {
		bonus += 3.0 * float32(st.Amplifier+1)
	}
	if wk, ok := session.PlayerEffect(EffectWeakness); ok {
		bonus -= 4.0 * float32(wk.Amplifier+1)
	}
	return bonus
}

// ResistanceDamageMultiplier returns the damage multiplier in [0.0, 1.0] from
// the Resistance effect (-20% damage per level, bypassed only by void/starve).
func (session *PlayerSession) ResistanceDamageMultiplier(cause string) float32 {
	if session == nil {
		return 1.0
	}
	switch cause {
	case "void", "out_of_world", "starve":
		return 1.0
	}
	if res, ok := session.PlayerEffect(EffectResistance); ok {
		mult := 1.0 - 0.20*float32(res.Amplifier+1)
		if mult < 0 {
			mult = 0
		}
		return mult
	}
	return 1.0
}

// JumpBoostLevel returns session's active Jump Boost level (1 = Jump Boost I,
// 2 = Jump Boost II, or 0 if not active).
func (session *PlayerSession) JumpBoostLevel() int32 {
	if session == nil {
		return 0
	}
	if jb, ok := session.PlayerEffect(EffectJumpBoost); ok {
		return jb.Amplifier + 1
	}
	return 0
}

// JumpBoostPower returns the extra vertical velocity (0.1 per level) granted by Jump Boost.
func (session *PlayerSession) JumpBoostPower() float32 {
	lvl := session.JumpBoostLevel()
	if lvl <= 0 {
		return 0
	}
	return 0.1 * float32(lvl)
}

// HasFireResistance reports whether session has Fire Resistance active.
func (session *PlayerSession) HasFireResistance() bool {
	return session.HasPlayerEffect(EffectFireResistance)
}

// HasWaterBreathing reports whether session has Water Breathing active.
func (session *PlayerSession) HasWaterBreathing() bool {
	return session.HasPlayerEffect(EffectWaterBreathing)
}

// HasSlowFalling reports whether session has Slow Falling active.
func (session *PlayerSession) HasSlowFalling() bool {
	return session.HasPlayerEffect(EffectSlowFalling)
}

// HasNightVision reports whether session has Night Vision active.
func (session *PlayerSession) HasNightVision() bool {
	return session.HasPlayerEffect(EffectNightVision)
}

// HasInvisibility reports whether session has Invisibility active.
func (session *PlayerSession) HasInvisibility() bool {
	return session.HasPlayerEffect(EffectInvisibility)
}

// TickAllEntityEffects steps active status effects on all non-player entities.
func (s *Server) TickAllEntityEffects() {
	if s == nil || s.entities == nil {
		return
	}
	es := s.peekEntityEffectState()
	if es == nil || es.activeCount.Load() == 0 {
		return
	}
	es.mu.Lock()
	if len(es.effects) == 0 {
		es.activeCount.Store(0)
		es.mu.Unlock()
		return
	}
	totalEnts := s.entities.Count()
	if totalEnts == 0 {
		clear(es.effects)
		es.activeCount.Store(0)
		es.mu.Unlock()
		return
	}
	type pendingTick struct {
		entityID int32
		inst     StatusEffectInstance
	}
	type pendingRemove struct {
		entityID int32
		effectID string
	}
	var (
		toFireBuf  [8]pendingTick
		expiredBuf [8]pendingRemove
		toFire     = toFireBuf[:0]
		expired    = expiredBuf[:0]
	)
	useLiveSet := len(es.effects) >= 4 && totalEnts <= len(es.effects)*4
	if useLiveSet {
		es.entScratch = s.entities.AppendAll(es.entScratch[:0])
		if es.liveSet == nil {
			es.liveSet = make(map[int32]struct{}, len(es.entScratch))
		} else {
			clear(es.liveSet)
		}
		for i := range es.entScratch {
			es.liveSet[es.entScratch[i].ID] = struct{}{}
		}
		clear(es.entScratch)
		es.entScratch = es.entScratch[:0]
	}
	deletedAny := false
	for entityID, m := range es.effects {
		var alive bool
		if useLiveSet {
			_, alive = es.liveSet[entityID]
		} else {
			alive = s.entities.Get(entityID) != nil
		}
		if !alive {
			delete(es.effects, entityID)
			deletedAny = true
			continue
		}
		for id, inst := range m {
			if shouldApplyPeriodicEffectCanonical(inst.ID, inst.Duration, inst.Amplifier) {
				toFire = append(toFire, pendingTick{entityID: entityID, inst: inst})
			}
			if !inst.IsInfinite() {
				inst.Duration--
				if inst.Duration <= 0 {
					delete(m, id)
					expired = append(expired, pendingRemove{entityID: entityID, effectID: id})
				} else {
					m[id] = inst
				}
			}
		}
		if len(m) == 0 {
			delete(es.effects, entityID)
			deletedAny = true
		}
	}
	if deletedAny {
		es.activeCount.Store(int32(len(es.effects)))
	}
	es.mu.Unlock()

	for _, item := range toFire {
		ent := s.entities.Get(item.entityID)
		if ent == nil {
			continue
		}
		switch item.inst.ID {
		case EffectRegeneration:
			s.healMobFromEffect(ent, 1.0)
		case EffectPoison:
			hp := s.MobHealth(ent.ID)
			if hp > 1.0 {
				dmg := float32(1.0)
				if hp-dmg < 1.0 {
					dmg = hp - 1.0
				}
				s.SetMobHealth(ent.ID, hp-dmg)
			}
		case EffectWither:
			s.damageOrKillMobFromEffect(ent, 1.0)
		}
	}
	for _, rem := range expired {
		if ent := s.entities.Get(rem.entityID); ent != nil {
			if rem.effectID == EffectWeakness && canonicalEffectID(ent.TypeName) == "minecraft:zombie_villager" {
				s.SetZombieVillagerWeakened(rem.entityID, false)
			}
			pos := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), pos.X, pos.Z, PlayRemoveMobEffect,
				EncodeRemoveMobEffectPacket(rem.entityID, rem.effectID))
		}
	}
}

func (s *Server) healMobFromEffect(ent *world.Entity, amount float32) {
	if s == nil || ent == nil || amount <= 0 {
		return
	}
	maxHP := MobMaxHealth(ent.TypeName)
	cur := s.MobHealth(ent.ID)
	if cur <= 0 || cur >= maxHP {
		return
	}
	next := cur + amount
	if next > maxHP {
		next = maxHP
	}
	s.SetMobHealth(ent.ID, next)
}

func (s *Server) damageOrKillMobFromEffect(ent *world.Entity, amount float32) {
	if s == nil || s.entities == nil || ent == nil || amount <= 0 {
		return
	}
	cur := s.MobHealth(ent.ID)
	if cur <= 0 {
		return
	}
	rem := cur - amount
	pos := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	if rem > 0 {
		s.SetMobHealth(ent.ID, rem)
		s.OnEntityDamagedWithEffects(ent.ID, false)
		s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayHurtAnimation, EncodeHurtAnimation(ent.ID, 0))
		return
	}
	s.OnEntityDiedWithEffects(ent.ID)
	s.SetMobHealth(ent.ID, 0)
	s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayEntityEvent, EncodeEntityEventPacket(ent.ID, EntityEventDeath))
	s.entities.Remove(ent.ID)
	s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{ent.ID}))
}
