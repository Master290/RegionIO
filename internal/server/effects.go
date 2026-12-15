package server

import (
	"math"
	"sync"
	"sync/atomic"

	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/world"
)

// Status effect protocol 775 (Minecraft 26.1.2) clientbound packet IDs.
const (
	PlayRemoveMobEffect int32 = 0x4e // clientbound remove_mob_effect
	PlayUpdateMobEffect int32 = 0x84 // clientbound update_mob_effect
)

// ClientboundUpdateMobEffectPacket bitflags.
const (
	MobEffectFlagAmbient  byte = 1 << 0 // 0x01
	MobEffectFlagVisible  byte = 1 << 1 // 0x02
	MobEffectFlagShowIcon byte = 1 << 2 // 0x04
	MobEffectFlagBlend    byte = 1 << 3 // 0x08
)

// InfiniteEffectDuration represents an infinite status effect duration (-1 ticks).
const InfiniteEffectDuration = itemmeta.InfiniteEffectDuration

// MobEffectCategory classifies whether an effect is beneficial, harmful, or neutral.
const (
	EffectCategoryBeneficial = itemmeta.EffectCategoryBeneficial
	EffectCategoryHarmful    = itemmeta.EffectCategoryHarmful
	EffectCategoryNeutral    = itemmeta.EffectCategoryNeutral
)

// Canonical vanilla 26.1.2 mob effect identifiers (re-exported from itemmeta).
const (
	EffectSpeed               = itemmeta.EffectSpeed
	EffectSlowness            = itemmeta.EffectSlowness
	EffectHaste               = itemmeta.EffectHaste
	EffectMiningFatigue       = itemmeta.EffectMiningFatigue
	EffectStrength            = itemmeta.EffectStrength
	EffectInstantHealth       = itemmeta.EffectInstantHealth
	EffectInstantDamage       = itemmeta.EffectInstantDamage
	EffectJumpBoost           = itemmeta.EffectJumpBoost
	EffectNausea              = itemmeta.EffectNausea
	EffectRegeneration        = itemmeta.EffectRegeneration
	EffectResistance          = itemmeta.EffectResistance
	EffectFireResistance      = itemmeta.EffectFireResistance
	EffectWaterBreathing      = itemmeta.EffectWaterBreathing
	EffectInvisibility        = itemmeta.EffectInvisibility
	EffectBlindness           = itemmeta.EffectBlindness
	EffectNightVision         = itemmeta.EffectNightVision
	EffectHunger              = itemmeta.EffectHunger
	EffectWeakness            = itemmeta.EffectWeakness
	EffectPoison              = itemmeta.EffectPoison
	EffectWither              = itemmeta.EffectWither
	EffectHealthBoost         = itemmeta.EffectHealthBoost
	EffectAbsorption          = itemmeta.EffectAbsorption
	EffectSaturation          = itemmeta.EffectSaturation
	EffectGlowing             = itemmeta.EffectGlowing
	EffectLevitation          = itemmeta.EffectLevitation
	EffectLuck                = itemmeta.EffectLuck
	EffectUnluck              = itemmeta.EffectUnluck
	EffectSlowFalling         = itemmeta.EffectSlowFalling
	EffectConduitPower        = itemmeta.EffectConduitPower
	EffectDolphinsGrace       = itemmeta.EffectDolphinsGrace
	EffectBadOmen             = itemmeta.EffectBadOmen
	EffectHeroOfTheVillage    = itemmeta.EffectHeroOfTheVillage
	EffectDarkness            = itemmeta.EffectDarkness
	EffectTrialOmen           = itemmeta.EffectTrialOmen
	EffectRaidOmen            = itemmeta.EffectRaidOmen
	EffectWindCharged         = itemmeta.EffectWindCharged
	EffectWeaving             = itemmeta.EffectWeaving
	EffectOozing              = itemmeta.EffectOozing
	EffectInfested            = itemmeta.EffectInfested
	EffectBreathOfTheNautilus = itemmeta.EffectBreathOfTheNautilus

	// Canonical enchantment identifiers used by combat/survival helpers.
	EnchantProtection           = "minecraft:protection"
	EnchantFireProtection       = "minecraft:fire_protection"
	EnchantFeatherFalling       = "minecraft:feather_falling"
	EnchantBlastProtection      = "minecraft:blast_protection"
	EnchantProjectileProtection = "minecraft:projectile_protection"
	EnchantRespiration          = "minecraft:respiration"
	EnchantAquaAffinity         = "minecraft:aqua_affinity"
	EnchantThorns               = "minecraft:thorns"
	EnchantDepthStrider         = "minecraft:depth_strider"
	EnchantFrostWalker          = "minecraft:frost_walker"
	EnchantBindingCurse         = "minecraft:binding_curse"
	EnchantSoulSpeed            = "minecraft:soul_speed"
	EnchantSwiftSneak           = "minecraft:swift_sneak"
	EnchantSharpness            = "minecraft:sharpness"
	EnchantSmite                = "minecraft:smite"
	EnchantBaneOfArthropods     = "minecraft:bane_of_arthropods"
	EnchantKnockback            = "minecraft:knockback"
	EnchantFireAspect           = "minecraft:fire_aspect"
	EnchantLooting              = "minecraft:looting"
	EnchantSweepingEdge         = "minecraft:sweeping_edge"
	EnchantEfficiency           = "minecraft:efficiency"
	EnchantSilkTouch            = "minecraft:silk_touch"
	EnchantUnbreaking           = "minecraft:unbreaking"
	EnchantFortune              = "minecraft:fortune"
	EnchantPower                = "minecraft:power"
	EnchantPunch                = "minecraft:punch"
	EnchantFlame                = "minecraft:flame"
	EnchantInfinity             = "minecraft:infinity"
	EnchantLuckOfTheSea         = "minecraft:luck_of_the_sea"
	EnchantLure                 = "minecraft:lure"
	EnchantLoyalty              = "minecraft:loyalty"
	EnchantImpaling             = "minecraft:impaling"
	EnchantRiptide              = "minecraft:riptide"
	EnchantChanneling           = "minecraft:channeling"
	EnchantMultishot            = "minecraft:multishot"
	EnchantQuickCharge          = "minecraft:quick_charge"
	EnchantPiercing             = "minecraft:piercing"
	EnchantDensity              = "minecraft:density"
	EnchantBreach               = "minecraft:breach"
	EnchantWindBurst            = "minecraft:wind_burst"
	EnchantMending              = "minecraft:mending"
	EnchantVanishingCurse       = "minecraft:vanishing_curse"
)

// MobEffectDef, StatusEffectInstance, and MobEffectRegistry re-export the pure
// vanilla 26.1.2 status effect definitions from internal/server/itemmeta.
type (
	MobEffectDef         = itemmeta.MobEffectDef
	StatusEffectInstance = itemmeta.StatusEffectInstance
	MobEffectRegistry    = itemmeta.MobEffectRegistry
)

func NewStatusEffectInstance(effectID string, duration, amplifier int32) StatusEffectInstance {
	return itemmeta.NewStatusEffectInstance(effectID, duration, amplifier)
}

func DefaultMobEffectRegistry() *MobEffectRegistry {
	return itemmeta.DefaultMobEffectRegistry()
}

func MobEffectByID(id string) (*MobEffectDef, bool) {
	return itemmeta.MobEffectByID(id)
}

func MobEffectByIndex(index int32) (*MobEffectDef, bool) {
	return itemmeta.MobEffectByIndex(index)
}

func canonicalEffectID(id string) string {
	return itemmeta.CanonicalEffectID(id)
}

// --- Network Packet Encoders & Decoders ---

// EncodeUpdateMobEffectPacket encodes a protocol 775 clientbound
// update_mob_effect (0x84) packet body matching
// ClientboundUpdateMobEffectPacket.STREAM_CODEC.
func EncodeUpdateMobEffectPacket(entityID int32, inst StatusEffectInstance, blend bool) []byte {
	def, ok := MobEffectByID(inst.ID)
	var holderID int32
	if ok {
		holderID = def.RegistryIndex
	}
	var flags byte
	if inst.Ambient {
		flags |= MobEffectFlagAmbient
	}
	if inst.ShowParticles {
		flags |= MobEffectFlagVisible
	}
	if inst.ShowIcon {
		flags |= MobEffectFlagShowIcon
	}
	if blend {
		flags |= MobEffectFlagBlend
	}

	w := protocol.NewWriter(24)
	w.VarInt(entityID)
	w.VarInt(holderID)
	w.VarInt(inst.Amplifier)
	w.VarInt(inst.Duration)
	w.Byte(flags)
	return w.Bytes()
}

// DecodeUpdateMobEffectPacket decodes a protocol 775 clientbound
// update_mob_effect (0x84) packet body.
func DecodeUpdateMobEffectPacket(r *protocol.Reader) (entityID int32, inst StatusEffectInstance, blend bool, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, StatusEffectInstance{}, false, err
	}
	holderID, err := r.VarInt()
	if err != nil {
		return 0, StatusEffectInstance{}, false, err
	}
	amp, err := r.VarInt()
	if err != nil {
		return 0, StatusEffectInstance{}, false, err
	}
	dur, err := r.VarInt()
	if err != nil {
		return 0, StatusEffectInstance{}, false, err
	}
	flags, err := r.ReadByte()
	if err != nil {
		return 0, StatusEffectInstance{}, false, err
	}
	effectID := EffectSpeed
	if def, ok := MobEffectByIndex(holderID); ok {
		effectID = def.ID
	}
	inst = StatusEffectInstance{
		ID:            effectID,
		Amplifier:     amp,
		Duration:      dur,
		Ambient:       (flags & MobEffectFlagAmbient) != 0,
		ShowParticles: (flags & MobEffectFlagVisible) != 0,
		ShowIcon:      (flags & MobEffectFlagShowIcon) != 0,
	}
	blend = (flags & MobEffectFlagBlend) != 0
	return entityID, inst, blend, nil
}

// EncodeRemoveMobEffectPacket encodes a protocol 775 clientbound
// remove_mob_effect (0x4e) packet body matching
// ClientboundRemoveMobEffectPacket.STREAM_CODEC.
func EncodeRemoveMobEffectPacket(entityID int32, effectID string) []byte {
	def, ok := MobEffectByID(effectID)
	var holderID int32
	if ok {
		holderID = def.RegistryIndex
	}
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.VarInt(holderID)
	return w.Bytes()
}

// DecodeRemoveMobEffectPacket decodes a protocol 775 clientbound
// remove_mob_effect (0x4e) packet body.
func DecodeRemoveMobEffectPacket(r *protocol.Reader) (entityID int32, effectID string, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, "", err
	}
	holderID, err := r.VarInt()
	if err != nil {
		return 0, "", err
	}
	if def, ok := MobEffectByIndex(holderID); ok {
		return entityID, def.ID, nil
	}
	return entityID, "", nil
}

// --- Effect Merge Rules ---

// MergeEffectInstance merges an incoming StatusEffectInstance into an existing
// instance of the same effect ID according to vanilla MobEffectInstance.update:
//   - A higher amplifier upgrades the amplifier and adopts the incoming duration.
//   - The same amplifier extends the duration if the incoming duration is longer
//     (or infinite).
//   - A lower amplifier does not downgrade the active effect, returning upgraded=false.
func MergeEffectInstance(existing, incoming StatusEffectInstance) (merged StatusEffectInstance, changed bool) {
	merged = existing.Clone()
	incoming = incoming.Clone()
	if merged.ID == "" {
		return incoming, true
	}
	if incoming.Amplifier > merged.Amplifier {
		merged.Amplifier = incoming.Amplifier
		merged.Duration = incoming.Duration
		merged.Ambient = incoming.Ambient
		merged.ShowParticles = incoming.ShowParticles
		merged.ShowIcon = incoming.ShowIcon
		return merged, true
	}
	if incoming.Amplifier == merged.Amplifier {
		incomingLonger := incoming.IsInfinite() && !merged.IsInfinite() ||
			(!merged.IsInfinite() && incoming.Duration > merged.Duration)
		if incomingLonger {
			merged.Duration = incoming.Duration
			merged.Ambient = incoming.Ambient
			merged.ShowParticles = incoming.ShowParticles
			merged.ShowIcon = incoming.ShowIcon
			return merged, true
		}
	}
	return merged, false
}

// --- Per-Player & Per-Entity Status Effect State ---

type playerEffectTracker struct {
	mu          sync.Mutex
	entries     []StatusEffectInstance // kept sorted ascending by ID
	effectCount atomic.Int32
	absorption  float32
}

func (tr *playerEffectTracker) findLocked(id string) int {
	for i := range tr.entries {
		if tr.entries[i].ID == id {
			return i
		}
		if tr.entries[i].ID > id {
			return -1
		}
	}
	return -1
}

func (tr *playerEffectTracker) insertSortedLocked(inst StatusEffectInstance) {
	pos := len(tr.entries)
	for i := range tr.entries {
		if tr.entries[i].ID >= inst.ID {
			if tr.entries[i].ID == inst.ID {
				tr.entries[i] = inst
				return
			}
			pos = i
			break
		}
	}
	tr.entries = append(tr.entries, StatusEffectInstance{})
	copy(tr.entries[pos+1:], tr.entries[pos:])
	tr.entries[pos] = inst
}

func (tr *playerEffectTracker) deleteAtLocked(idx int) {
	copy(tr.entries[idx:], tr.entries[idx+1:])
	tr.entries[len(tr.entries)-1] = StatusEffectInstance{}
	tr.entries = tr.entries[:len(tr.entries)-1]
}

type entityEffectTracker struct {
	mu          sync.Mutex
	effects     map[int32]map[string]StatusEffectInstance
	activeCount atomic.Int32
	entScratch  []world.Entity
	liveSet     map[int32]struct{}
}

func peekPlayerEffectTracker(session *PlayerSession) *playerEffectTracker {
	if session == nil {
		return nil
	}
	return session.state.effects.Load()
}

func (session *PlayerSession) hasAnyPlayerEffects() bool {
	if session == nil {
		return false
	}
	tr := peekPlayerEffectTracker(session)
	return tr != nil && tr.effectCount.Load() > 0
}

func getPlayerEffectTracker(session *PlayerSession) *playerEffectTracker {
	if session == nil {
		return nil
	}
	return loadOrInitCore(&session.state.effects, func() *playerEffectTracker {
		return &playerEffectTracker{}
	})
}

func (s *Server) peekEntityEffectState() *entityEffectTracker {
	if s == nil {
		return nil
	}
	return s.core.entityEffects.Load()
}

func (s *Server) entityEffectState() *entityEffectTracker {
	if s == nil {
		return &entityEffectTracker{
			effects: make(map[int32]map[string]StatusEffectInstance),
		}
	}
	return loadOrInitCore(&s.core.entityEffects, func() *entityEffectTracker {
		return &entityEffectTracker{
			effects: make(map[int32]map[string]StatusEffectInstance),
		}
	})
}

// AbsorptionHealth returns the player's current absorption hearts (golden hearts).
func (session *PlayerSession) AbsorptionHealth() float32 {
	if session == nil {
		return 0
	}
	tr := getPlayerEffectTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.absorption
}

// SetAbsorptionHealth sets the player's current absorption hearts (clamped >= 0).
func (session *PlayerSession) SetAbsorptionHealth(amount float32) {
	if session == nil {
		return
	}
	if amount < 0 {
		amount = 0
	}
	tr := getPlayerEffectTracker(session)
	tr.mu.Lock()
	tr.absorption = amount
	tr.mu.Unlock()
}

// PlayerEffects returns a sorted slice of all active status effects on session.
func (session *PlayerSession) PlayerEffects() []StatusEffectInstance {
	if session == nil {
		return nil
	}
	tr := peekPlayerEffectTracker(session)
	if tr == nil || tr.effectCount.Load() == 0 {
		return nil
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.entries) == 0 {
		return nil
	}
	out := make([]StatusEffectInstance, len(tr.entries))
	for i, inst := range tr.entries {
		out[i] = inst.Clone()
	}
	return out
}

// PlayerEffect returns the active StatusEffectInstance for effectID on session, if present.
func (session *PlayerSession) PlayerEffect(effectID string) (StatusEffectInstance, bool) {
	if session == nil {
		return StatusEffectInstance{}, false
	}
	tr := peekPlayerEffectTracker(session)
	if tr == nil || tr.effectCount.Load() == 0 {
		return StatusEffectInstance{}, false
	}
	id := canonicalEffectID(effectID)
	tr.mu.Lock()
	idx := tr.findLocked(id)
	if idx < 0 {
		tr.mu.Unlock()
		return StatusEffectInstance{}, false
	}
	inst := tr.entries[idx]
	tr.mu.Unlock()
	return inst.Clone(), true
}

// HasPlayerEffect reports whether session currently has effectID active.
func (session *PlayerSession) HasPlayerEffect(effectID string) bool {
	if session == nil {
		return false
	}
	tr := peekPlayerEffectTracker(session)
	if tr == nil || tr.effectCount.Load() == 0 {
		return false
	}
	id := canonicalEffectID(effectID)
	tr.mu.Lock()
	ok := tr.findLocked(id) >= 0
	tr.mu.Unlock()
	return ok
}

// ApplyPlayerEffect applies inst to session with scale 1.0 (executing instant
// health/damage/saturation immediately or adding/upgrading timed effects,
// broadcasting UpdateMobEffect, and firing advancement triggers).
func (s *Server) ApplyPlayerEffect(session *PlayerSession, inst StatusEffectInstance) bool {
	return s.ApplyPlayerEffectScaled(session, inst, 1.0)
}

// ApplyPlayerEffectScaled applies inst to session scaled by distance attenuation
// (1.0 for direct drink/application, (0, 1] for splash/lingering potions).
func (s *Server) ApplyPlayerEffectScaled(session *PlayerSession, inst StatusEffectInstance, scale float64) bool {
	if session == nil || session.IsDead() {
		return false
	}
	inst = inst.Clone()
	def, ok := MobEffectByID(inst.ID)
	if !ok {
		return false
	}
	if inst.Amplifier < 0 {
		inst.Amplifier = 0
	}
	if scale <= 0 {
		return false
	}
	if scale > 1.0 {
		scale = 1.0
	}

	// Handle instantaneous effects (instant_health, instant_damage, saturation).
	switch def.ID {
	case EffectInstantHealth:
		base := float64(int(4) << minInt32(inst.Amplifier, 20))
		amount := float32(math.Floor(scale*base + 0.5))
		if amount < 1.0 {
			amount = 1.0
		}
		if s != nil {
			s.HealPlayer(session, amount)
		}
		return true

	case EffectInstantDamage:
		base := float64(int(6) << minInt32(inst.Amplifier, 20))
		amount := float32(math.Floor(scale*base + 0.5))
		if amount < 1.0 {
			amount = 1.0
		}
		if s != nil {
			s.DamagePlayerWithEffects(session, amount, "magic")
		}
		return true

	case EffectSaturation:
		if inst.Duration <= 1 {
			ticks := int32(1)
			s.applySaturationEffectTick(session, inst.Amplifier, ticks)
			return true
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

	tr := getPlayerEffectTracker(session)
	tr.mu.Lock()
	idx := tr.findLocked(def.ID)
	var active StatusEffectInstance
	changed := false
	if idx < 0 {
		active = inst
		tr.insertSortedLocked(active)
		tr.effectCount.Store(int32(len(tr.entries)))
		changed = true
	} else {
		active, changed = MergeEffectInstance(tr.entries[idx], inst)
		if changed {
			tr.entries[idx] = active
		}
	}
	if changed && def.ID == EffectAbsorption {
		absHearts := float32(4 * (active.Amplifier + 1))
		if absHearts > tr.absorption {
			tr.absorption = absHearts
		}
	}
	tr.mu.Unlock()

	if !changed {
		return false
	}

	s.sendUpdateMobEffect(session, active, true)
	if s != nil {
		s.TriggerEffectsChanged(session)
	}
	return true
}

// RemovePlayerEffect removes effectID from session and sends RemoveMobEffect (0x4e).
func (s *Server) RemovePlayerEffect(session *PlayerSession, effectID string) bool {
	if session == nil {
		return false
	}
	id := canonicalEffectID(effectID)
	tr := getPlayerEffectTracker(session)
	tr.mu.Lock()
	idx := tr.findLocked(id)
	exists := idx >= 0
	if exists {
		tr.deleteAtLocked(idx)
		tr.effectCount.Store(int32(len(tr.entries)))
		if id == EffectAbsorption {
			tr.absorption = 0
		}
	}
	tr.mu.Unlock()

	if !exists {
		return false
	}
	s.sendRemoveMobEffect(session, id)
	return true
}

// ClearPlayerEffects removes all active status effects from session (e.g. when
// drinking milk or dying) and sends RemoveMobEffect packets for each cleared effect.
func (s *Server) ClearPlayerEffects(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	tr := getPlayerEffectTracker(session)
	tr.mu.Lock()
	if len(tr.entries) == 0 {
		tr.absorption = 0
		tr.mu.Unlock()
		return 0
	}
	removed := make([]string, len(tr.entries))
	for i, inst := range tr.entries {
		removed[i] = inst.ID
	}
	clear(tr.entries)
	tr.entries = tr.entries[:0]
	tr.effectCount.Store(0)
	tr.absorption = 0
	tr.mu.Unlock()

	for _, id := range removed {
		s.sendRemoveMobEffect(session, id)
	}
	return len(removed)
}

func (s *Server) sendUpdateMobEffect(session *PlayerSession, inst StatusEffectInstance, blend bool) {
	if session == nil {
		return
	}
	pkt := EncodeUpdateMobEffectPacket(session.EntityID, inst, blend)
	if session.send != nil {
		_ = session.send(PlayUpdateMobEffect, pkt)
	}
	if s != nil {
		snap := session.Snapshot()
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunkExcept(snap.Dimension, cx, cz, session.Profile.UUID, PlayUpdateMobEffect, pkt)
	}
}

func (s *Server) sendRemoveMobEffect(session *PlayerSession, effectID string) {
	if session == nil {
		return
	}
	pkt := EncodeRemoveMobEffectPacket(session.EntityID, effectID)
	if session.send != nil {
		_ = session.send(PlayRemoveMobEffect, pkt)
	}
	if s != nil {
		snap := session.Snapshot()
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunkExcept(snap.Dimension, cx, cz, session.Profile.UUID, PlayRemoveMobEffect, pkt)
	}
}

// SendPlayerActiveEffects sends UpdateMobEffect packets for all active status
// effects on session (useful upon login, dimension change, or respawn).
func (s *Server) SendPlayerActiveEffects(session *PlayerSession) error {
	if session == nil || session.send == nil {
		return nil
	}
	for _, inst := range session.PlayerEffects() {
		if err := session.send(PlayUpdateMobEffect, EncodeUpdateMobEffectPacket(session.EntityID, inst, false)); err != nil {
			return err
		}
	}
	return nil
}
