package server

import (
	"math"
	"math/rand"
	"sort"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// --- Entity Status Effects (Mobs & Undead Inversion) ---

// IsUndeadEntityType reports whether entityType is an undead mob (where Instant
// Health deals damage, Instant Damage heals, and Poison/Regeneration are ignored).
func IsUndeadEntityType(entityType string) bool {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entityType)), "minecraft:")
	switch name {
	case "zombie", "skeleton", "wither_skeleton", "zombified_piglin", "drowned",
		"husk", "stray", "bogged", "parched", "phantom", "wither",
		"zombie_villager", "zoglin", "skeleton_horse", "zombie_horse", "camel_husk", "zombie_nautilus":
		return true
	default:
		return false
	}
}

// ApplyEntityEffectScaled applies inst to a non-player living entity in s.entities,
// respecting undead inversion for Instant Health / Instant Damage and immunity
// to Poison / Regeneration.
func (s *Server) ApplyEntityEffectScaled(entityID int32, inst StatusEffectInstance, scale float64) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.IsItem() || ent.IsExperienceOrb() {
		return false
	}
	inst = inst.Clone()
	def, ok := MobEffectByID(inst.ID)
	if !ok || scale <= 0 {
		return false
	}
	if scale > 1.0 {
		scale = 1.0
	}
	if inst.Amplifier < 0 {
		inst.Amplifier = 0
	}

	if IsBossImmuneToStatusEffect(ent.TypeName, def.ID) {
		return false
	}
	if def.ID == EffectWither && canonicalResourceName(ent.TypeName) == MobTypeWitherSkeleton {
		return false
	}

	undead := IsUndeadEntityType(ent.TypeName)

	switch def.ID {
	case EffectInstantHealth:
		if undead {
			base := float64(int(6) << minInt32(inst.Amplifier, 20))
			dmg := float32(math.Floor(scale*base + 0.5))
			s.damageOrKillMobFromEffect(ent, dmg)
		} else {
			base := float64(int(4) << minInt32(inst.Amplifier, 20))
			heal := float32(math.Floor(scale*base + 0.5))
			s.healMobFromEffect(ent, heal)
		}
		return true

	case EffectInstantDamage:
		if undead {
			base := float64(int(4) << minInt32(inst.Amplifier, 20))
			heal := float32(math.Floor(scale*base + 0.5))
			s.healMobFromEffect(ent, heal)
		} else {
			base := float64(int(6) << minInt32(inst.Amplifier, 20))
			dmg := float32(math.Floor(scale*base + 0.5))
			if canonicalResourceName(ent.TypeName) == MobTypeWitch {
				mgr := s.illagerManager()
				mgr.mu.RLock()
				splashOwner := mgr.activeSplashOwnerID
				mgr.mu.RUnlock()
				dmg = ComputeWitchDamageAfterMagicAbsorb2612(ent.ID, splashOwner, "indirect_magic", dmg)
			}
			if dmg > 0 {
				s.damageOrKillMobFromEffect(ent, dmg)
			}
		}
		return true

	case EffectRegeneration:
		if undead {
			return false
		}

	case EffectPoison:
		if undead || IsSpiderFamilyMob(ent.TypeName) {
			return false
		}
	}

	if !inst.IsInfinite() {
		if scale < 1.0 {
			inst.Duration = int32(scale*float64(inst.Duration) + 0.5)
		}
		if inst.Duration <= 0 {
			return false
		}
	}

	es := s.entityEffectState()
	es.mu.Lock()
	m := es.effects[entityID]
	if m == nil {
		m = make(map[string]StatusEffectInstance)
		es.effects[entityID] = m
	}
	existing, exists := m[def.ID]
	var active StatusEffectInstance
	changed := false
	if !exists {
		active = inst
		m[def.ID] = active
		es.activeCount.Store(int32(len(es.effects)))
		changed = true
	} else {
		active, changed = MergeEffectInstance(existing, inst)
		if changed {
			m[def.ID] = active
		}
	}
	es.mu.Unlock()

	if changed {
		pos := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), pos.X, pos.Z, PlayUpdateMobEffect,
			EncodeUpdateMobEffectPacket(entityID, active, true))
	}
	if !exists && def.ID == EffectWeakness && canonicalEffectID(ent.TypeName) == "minecraft:zombie_villager" {
		s.SetZombieVillagerWeakened(entityID, true)
	}
	return changed
}

// EntityEffects returns all active status effects on entityID.
func (s *Server) EntityEffects(entityID int32) []StatusEffectInstance {
	if s == nil {
		return nil
	}
	es := s.entityEffectState()
	es.mu.Lock()
	defer es.mu.Unlock()
	m := es.effects[entityID]
	if len(m) == 0 {
		return nil
	}
	out := make([]StatusEffectInstance, 0, len(m))
	for _, inst := range m {
		out = append(out, inst.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// --- 26.1.2 Trial Chambers Status Effect Mechanics (Wind Charged, Weaving, Oozing, Infested) ---

// HasEntityEffect reports whether entityID currently has effectID active.
func (s *Server) HasEntityEffect(entityID int32, effectID string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	es := s.peekEntityEffectState()
	if es == nil || es.activeCount.Load() == 0 {
		return false
	}
	id := canonicalEffectID(effectID)
	es.mu.Lock()
	defer es.mu.Unlock()
	m := es.effects[entityID]
	if m == nil {
		return false
	}
	_, ok := m[id]
	return ok
}

// WeavingCobwebSpeedMultiplier returns the horizontal cobweb movement speed
// multiplier: 0.50 when Weaving (`minecraft:weaving`) is active (double the
// normal 0.25 cobweb speed), or 0.25 otherwise.
func WeavingCobwebSpeedMultiplier(hasWeaving bool) float32 {
	if hasWeaving {
		return 0.50
	}
	return 0.25
}

// CobwebSpeedMultiplier returns session's cobweb movement speed multiplier
// (0.50 with `minecraft:weaving`, 0.25 without).
func (session *PlayerSession) CobwebSpeedMultiplier() float32 {
	if session == nil {
		return 0.25
	}
	return WeavingCobwebSpeedMultiplier(session.HasPlayerEffect(EffectWeaving))
}

// TriggerWindChargedDeathBurst emits a vanilla Wind Charged death burst at
// (x, y, z) in dim, knocking back nearby living entities within a 3.5-block
// radius without destroying blocks. Returns the number of knocked-back entities.
func (s *Server) TriggerWindChargedDeathBurst(dim string, x, y, z float64, dyingEntityID int32) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	const burstRadius = 3.5
	knocked := 0

	if s.entities != nil {
		cx := int32(int64(math.Floor(x)) >> 4)
		cz := int32(int64(math.Floor(z)) >> 4)
		ents := s.entities.AppendInChunkRange(nil, cx, cz, 1)
		for i := range ents {
			ent := &ents[i]
			if ent.ID == dyingEntityID || ent.EffectiveDimension() != normDim || ent.IsItem() || ent.IsExperienceOrb() {
				continue
			}
			dx := ent.X - x
			dy := ent.Y - y
			dz := ent.Z - z
			dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
			if dist > burstRadius {
				continue
			}
			scale := 1.0 - dist/burstRadius
			horiz := math.Sqrt(dx*dx + dz*dz)
			s.entities.Update(ent.ID, func(live *world.Entity) {
				if horiz > 1e-4 {
					live.X += (dx / horiz) * 0.8 * scale
					live.Z += (dz / horiz) * 0.8 * scale
				}
				live.Y += 0.45 * scale
			})
			knocked++
		}
	}
	return knocked
}

// TriggerWeavingDeathCobwebs places 2..3 `minecraft:cobweb` blocks in
// replaceable air positions with solid support below around (x, y, z) in dim,
// matching vanilla WeavingMobEffect.spawnCobwebsRandomlyAround.
func (s *Server) TriggerWeavingDeathCobwebs(dim string, x, y, z float64) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	cobwebState, ok := world.BlockStateIDByProperties("minecraft:cobweb", nil)
	if !ok || cobwebState == world.StateAir {
		return 0
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))

	offsets := [][3]int{
		{0, 0, 0},
		{1, 0, 0},
		{-1, 0, 0},
		{0, 0, 1},
		{0, 0, -1},
		{1, 0, 1},
		{-1, 0, -1},
		{1, 0, -1},
		{-1, 0, 1},
	}
	placed := 0
	for _, off := range offsets {
		if placed >= 3 {
			break
		}
		tx, ty, tz := bx+off[0], by+off[1], bz+off[2]
		if cache.GetBlock(tx, ty, tz) != world.StateAir {
			continue
		}
		if valid, lightChunks := cache.SetBlockWithLight(tx, ty, tz, cobwebState); valid {
			s.broadcastBlockAndLightUpdate(tx, ty, tz, cobwebState, lightChunks)
		} else {
			cache.SetBlock(tx, ty, tz, cobwebState)
		}
		placed++
	}
	return placed
}

// TriggerOozingDeathSlimes spawns 2 small `minecraft:slime` entities at
// (x, y, z) in dim when a non-slime entity with `minecraft:oozing` dies,
// matching vanilla OozingMobEffect.onMobRemoved.
func (s *Server) TriggerOozingDeathSlimes(dim string, x, y, z float64, dyingTypeName string) []int32 {
	if s == nil || s.entities == nil {
		return nil
	}
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(dyingTypeName)), "minecraft:")
	if short == "slime" {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	slimeType := registry.EntityTypeIndex("minecraft:slime")
	if slimeType < 0 {
		slimeType = 1
	}
	spawned := make([]int32, 0, 2)
	for i := 0; i < 2; i++ {
		offset := float64(i)*0.5 - 0.25
		id := s.entities.Add(&world.Entity{
			TypeID:    slimeType,
			TypeName:  "minecraft:slime",
			Dimension: normDim,
			X:         x + offset,
			Y:         y,
			Z:         z + offset,
		})
		s.SetMobHealth(id, 4.0)
		spawned = append(spawned, id)
	}
	return spawned
}

// TriggerInfestedDamageSilverfish spawns 1..2 `minecraft:silverfish` entities
// at (x, y, z) in dim when a non-silverfish entity with `minecraft:infested`
// takes damage (10% vanilla chance, or guaranteed when force is true),
// matching vanilla InfestedMobEffect.onMobHurt.
func (s *Server) TriggerInfestedDamageSilverfish(dim string, x, y, z float64, hurtTypeName string, force bool) []int32 {
	if s == nil || s.entities == nil {
		return nil
	}
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(hurtTypeName)), "minecraft:")
	if short == "silverfish" {
		return nil
	}
	if !force && rand.Float32() >= 0.10 {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	sfType := registry.EntityTypeIndex("minecraft:silverfish")
	if sfType < 0 {
		sfType = 1
	}
	count := 1 + rand.Intn(2)
	if force {
		count = 2
	}
	spawned := make([]int32, 0, count)
	for i := 0; i < count; i++ {
		id := s.entities.Add(&world.Entity{
			TypeID:    sfType,
			TypeName:  "minecraft:silverfish",
			Dimension: normDim,
			X:         x,
			Y:         y + 0.25,
			Z:         z,
		})
		s.SetMobHealth(id, MobMaxHealth("minecraft:silverfish"))
		spawned = append(spawned, id)
	}
	return spawned
}

// OnEntityDamagedWithEffects checks if entityID has `minecraft:infested` and
// triggers silverfish spawning on damage.
func (s *Server) OnEntityDamagedWithEffects(entityID int32, forceInfested bool) []int32 {
	if s == nil || s.entities == nil || !s.HasEntityEffect(entityID, EffectInfested) {
		return nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return nil
	}
	return s.TriggerInfestedDamageSilverfish(ent.EffectiveDimension(), ent.X, ent.Y, ent.Z, ent.TypeName, forceInfested)
}

// OnPlayerDamagedWithEffects checks if session has `minecraft:infested` and
// triggers silverfish spawning on damage.
func (s *Server) OnPlayerDamagedWithEffects(session *PlayerSession, forceInfested bool) []int32 {
	if s == nil || session == nil || !session.HasPlayerEffect(EffectInfested) {
		return nil
	}
	snap := session.Snapshot()
	return s.TriggerInfestedDamageSilverfish(snap.Dimension, snap.X, snap.Y, snap.Z, "minecraft:player", forceInfested)
}

// OnEntityDiedWithEffects triggers any active death-triggered status effects
// (`minecraft:wind_charged`, `minecraft:weaving`, `minecraft:oozing`) on
// entityID and clears its tracked status effects.
func (s *Server) OnEntityDiedWithEffects(entityID int32) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return
	}
	dim := ent.EffectiveDimension()
	if s.HasEntityEffect(entityID, EffectWindCharged) {
		s.TriggerWindChargedDeathBurst(dim, ent.X, ent.Y, ent.Z, entityID)
	}
	if s.HasEntityEffect(entityID, EffectWeaving) {
		s.TriggerWeavingDeathCobwebs(dim, ent.X, ent.Y, ent.Z)
	}
	if s.HasEntityEffect(entityID, EffectOozing) {
		s.TriggerOozingDeathSlimes(dim, ent.X, ent.Y, ent.Z, ent.TypeName)
	}
	if es := s.peekEntityEffectState(); es != nil {
		es.mu.Lock()
		delete(es.effects, entityID)
		es.activeCount.Store(int32(len(es.effects)))
		es.mu.Unlock()
	}
}

// OnPlayerDiedWithEffects triggers any active death-triggered status effects
// (`minecraft:wind_charged`, `minecraft:weaving`, `minecraft:oozing`) on
// session and clears session's active status effects.
func (s *Server) OnPlayerDiedWithEffects(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	snap := session.Snapshot()
	if session.HasPlayerEffect(EffectWindCharged) {
		s.TriggerWindChargedDeathBurst(snap.Dimension, snap.X, snap.Y, snap.Z, session.EntityID)
	}
	if session.HasPlayerEffect(EffectWeaving) {
		s.TriggerWeavingDeathCobwebs(snap.Dimension, snap.X, snap.Y, snap.Z)
	}
	if session.HasPlayerEffect(EffectOozing) {
		s.TriggerOozingDeathSlimes(snap.Dimension, snap.X, snap.Y, snap.Z, "minecraft:player")
	}
	s.ClearPlayerEffects(session)
}

// --- NBT Serialization (Vanilla 26.1.2 "active_effects" Format) ---

// EncodeEffectInstanceNBT serializes one StatusEffectInstance into a vanilla
// 26.1.2 MobEffectInstance NBT compound.
func EncodeEffectInstanceNBT(inst StatusEffectInstance) *nbt.Compound {
	inst = inst.Clone()
	var ambientByte, particlesByte, iconByte byte
	if inst.Ambient {
		ambientByte = 1
	}
	if inst.ShowParticles {
		particlesByte = 1
	}
	if inst.ShowIcon {
		iconByte = 1
	}
	return nbt.NewCompound().
		Set("id", nbt.String(inst.ID)).
		Set("amplifier", nbt.Byte(inst.Amplifier)).
		Set("duration", nbt.Int(inst.Duration)).
		Set("ambient", nbt.Byte(ambientByte)).
		Set("show_particles", nbt.Byte(particlesByte)).
		Set("show_icon", nbt.Byte(iconByte))
}

// DecodeEffectInstanceNBT parses a vanilla 26.1.2 MobEffectInstance NBT compound.
func DecodeEffectInstanceNBT(comp *nbt.Compound) (StatusEffectInstance, bool) {
	if comp == nil {
		return StatusEffectInstance{}, false
	}
	idTag, ok := comp.Get("id")
	if !ok {
		return StatusEffectInstance{}, false
	}
	idStr, ok := idTag.(nbt.String)
	if !ok {
		return StatusEffectInstance{}, false
	}
	id := canonicalEffectID(string(idStr))
	if _, valid := MobEffectByID(id); !valid {
		return StatusEffectInstance{}, false
	}

	inst := StatusEffectInstance{
		ID:            id,
		Duration:      600,
		ShowParticles: true,
		ShowIcon:      true,
	}
	if ampTag, ok := comp.Get("amplifier"); ok {
		switch v := ampTag.(type) {
		case nbt.Byte:
			inst.Amplifier = int32(uint8(v))
		case nbt.Int:
			inst.Amplifier = int32(v)
		}
	}
	if durTag, ok := comp.Get("duration"); ok {
		if v, ok := durTag.(nbt.Int); ok {
			inst.Duration = int32(v)
		}
	}
	if ambTag, ok := comp.Get("ambient"); ok {
		if v, ok := ambTag.(nbt.Byte); ok {
			inst.Ambient = v != 0
		}
	}
	if partTag, ok := comp.Get("show_particles"); ok {
		if v, ok := partTag.(nbt.Byte); ok {
			inst.ShowParticles = v != 0
		}
	}
	if iconTag, ok := comp.Get("show_icon"); ok {
		if v, ok := iconTag.(nbt.Byte); ok {
			inst.ShowIcon = v != 0
		}
	}
	return inst, true
}

// EncodePlayerEffectsNBT serializes all active status effects on session as a
// vanilla 26.1.2 "active_effects" NBT list of compounds.
func EncodePlayerEffectsNBT(session *PlayerSession) nbt.List {
	effects := session.PlayerEffects()
	elems := make([]nbt.Tag, 0, len(effects))
	for _, inst := range effects {
		elems = append(elems, EncodeEffectInstanceNBT(inst))
	}
	return nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	}
}

// DecodePlayerEffectsNBT restores session's active status effects from a
// vanilla 26.1.2 "active_effects" NBT list.
func DecodePlayerEffectsNBT(session *PlayerSession, list nbt.List) {
	if session == nil {
		return
	}
	tr := getPlayerEffectTracker(session)
	tr.mu.Lock()
	clear(tr.entries)
	tr.entries = tr.entries[:0]
	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok {
			continue
		}
		if inst, valid := DecodeEffectInstanceNBT(comp); valid {
			tr.insertSortedLocked(inst)
			if inst.ID == EffectAbsorption {
				abs := float32(4 * (inst.Amplifier + 1))
				if abs > tr.absorption {
					tr.absorption = abs
				}
			}
		}
	}
	tr.effectCount.Store(int32(len(tr.entries)))
	tr.mu.Unlock()
}

// SaveEffectsToPlayerCompound writes session's active status effects and
// AbsorptionAmount onto a playerdata root NBT compound.
func SaveEffectsToPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	list := EncodePlayerEffectsNBT(session)
	if len(list.Elems) > 0 {
		root.Set("active_effects", list)
	}
	if abs := session.AbsorptionHealth(); abs > 0 {
		root.Set("AbsorptionAmount", nbt.Float(abs))
	}
}

// LoadEffectsFromPlayerCompound restores session's active status effects and
// AbsorptionAmount from a playerdata root NBT compound.
func LoadEffectsFromPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	if tag, ok := root.Get("active_effects"); ok {
		switch list := tag.(type) {
		case nbt.List:
			DecodePlayerEffectsNBT(session, list)
		case *nbt.List:
			if list != nil {
				DecodePlayerEffectsNBT(session, *list)
			}
		}
	}
	if tag, ok := root.Get("AbsorptionAmount"); ok {
		if f, ok := tag.(nbt.Float); ok && f >= 0 {
			session.SetAbsorptionHealth(float32(f))
		}
	}
}
