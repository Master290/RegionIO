package server

import (
	"math"
	"slices"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// Vanilla 26.1.2 splash and lingering potion constants, level events, and sounds.
const (
	SplashPotionRadius              float64 = 4.0
	WaterSplashSensitiveDamage      float32 = 1.0
	LingeringCloudInitialRadius     float32 = 3.0
	LingeringCloudMinRadius         float32 = 0.5
	LingeringCloudRadiusOnUse       float32 = -0.5
	LingeringCloudDefaultDuration   int32   = 600 // 30 seconds at 20 TPS
	LingeringCloudWaitTime          int32   = 10  // 0.5 seconds before first application
	LingeringCloudReapplyDelayTicks int32   = 20  // 1.0 second per-entity cooldown

	// DefaultPotionWaterColorRGB is the default water bottle RGB color (0x385DC6 = -13083194).
	DefaultPotionWaterColorRGB = itemmeta.DefaultPotionWaterColorRGB

	// DataComponentPotionContents is the BuiltInRegistries.DATA_COMPONENT_TYPE index
	// for "minecraft:potion_contents" in Minecraft 26.1.2 (protocol 775).
	DataComponentPotionContents = itemmeta.DataComponentPotionContents

	// Vanilla LevelEvent IDs for splash/lingering potion impact particles + glass break sound.
	LevelEventParticlesSpellPotionBreak   int32 = 2002
	LevelEventParticlesInstantPotionBreak int32 = 2007

	// Vanilla potion sound events.
	SoundSplashPotionBreak    = "minecraft:entity.splash_potion.break"
	SoundSplashPotionThrow    = "minecraft:entity.splash_potion.throw"
	SoundLingeringPotionThrow = "minecraft:entity.lingering_potion.throw"
	SoundGenericDrink         = "minecraft:entity.generic.drink"
)

// Canonical vanilla 26.1.2 potion identifiers (BuiltInRegistries.POTION).
const (
	PotionWater              = recipes.PotionWater
	PotionMundane            = recipes.PotionMundane
	PotionThick              = recipes.PotionThick
	PotionAwkward            = recipes.PotionAwkward
	PotionNightVision        = recipes.PotionNightVision
	PotionLongNightVision    = recipes.PotionLongNightVision
	PotionInvisibility       = recipes.PotionInvisibility
	PotionLongInvisibility   = recipes.PotionLongInvisibility
	PotionLeaping            = recipes.PotionLeaping
	PotionLongLeaping        = recipes.PotionLongLeaping
	PotionStrongLeaping      = recipes.PotionStrongLeaping
	PotionFireResistance     = recipes.PotionFireResistance
	PotionLongFireResistance = recipes.PotionLongFireResistance
	PotionSwiftness          = recipes.PotionSwiftness
	PotionLongSwiftness      = recipes.PotionLongSwiftness
	PotionStrongSwiftness    = recipes.PotionStrongSwiftness
	PotionSlowness           = recipes.PotionSlowness
	PotionLongSlowness       = recipes.PotionLongSlowness
	PotionStrongSlowness     = recipes.PotionStrongSlowness
	PotionTurtleMaster       = recipes.PotionTurtleMaster
	PotionLongTurtleMaster   = recipes.PotionLongTurtleMaster
	PotionStrongTurtleMaster = recipes.PotionStrongTurtleMaster
	PotionWaterBreathing     = recipes.PotionWaterBreathing
	PotionLongWaterBreathing = recipes.PotionLongWaterBreathing
	PotionHealing            = recipes.PotionHealing
	PotionStrongHealing      = recipes.PotionStrongHealing
	PotionHarming            = recipes.PotionHarming
	PotionStrongHarming      = recipes.PotionStrongHarming
	PotionPoison             = recipes.PotionPoison
	PotionLongPoison         = recipes.PotionLongPoison
	PotionStrongPoison       = recipes.PotionStrongPoison
	PotionRegeneration       = recipes.PotionRegeneration
	PotionLongRegeneration   = recipes.PotionLongRegeneration
	PotionStrongRegeneration = recipes.PotionStrongRegeneration
	PotionStrength           = recipes.PotionStrength
	PotionLongStrength       = recipes.PotionLongStrength
	PotionStrongStrength     = recipes.PotionStrongStrength
	PotionWeakness           = recipes.PotionWeakness
	PotionLongWeakness       = recipes.PotionLongWeakness
	PotionLuck               = recipes.PotionLuck
	PotionSlowFalling        = recipes.PotionSlowFalling
	PotionLongSlowFalling    = recipes.PotionLongSlowFalling
	PotionWindCharged        = recipes.PotionWindCharged
	PotionWeaving            = recipes.PotionWeaving
	PotionOozing             = recipes.PotionOozing
	PotionInfested           = recipes.PotionInfested
)

// PotionDef, PotionRegistry, and PotionContentsComponent re-export the pure
// vanilla 26.1.2 potion types from internal/server/itemmeta.
type (
	PotionDef               = itemmeta.PotionDef
	PotionRegistry          = itemmeta.PotionRegistry
	PotionContentsComponent = itemmeta.PotionContentsComponent
)

func DefaultPotionRegistry() *PotionRegistry { return itemmeta.DefaultPotionRegistry() }

func PotionByID(id string) (*PotionDef, bool) { return itemmeta.PotionByID(id) }

func PotionByIndex(index int32) (*PotionDef, bool) { return itemmeta.PotionByIndex(index) }

func PotionEffects(potionID string) []StatusEffectInstance { return itemmeta.PotionEffects(potionID) }

func PotionHasInstantEffect(potionID string) bool { return itemmeta.PotionHasInstantEffect(potionID) }

func PotionColor(potionID string) int32 { return itemmeta.PotionColor(potionID) }

func canonicalPotionID(id string) string { return recipes.CanonicalPotionID(id) }

// --- Potion Item Classification & Per-Slot Potion Metadata ---

func IsPotionItem(stack world.ItemStack) bool { return itemmeta.IsPotionItem(stack) }

func IsDrinkablePotionItem(stack world.ItemStack) bool { return itemmeta.IsDrinkablePotionItem(stack) }

func IsSplashPotionItem(stack world.ItemStack) bool { return itemmeta.IsSplashPotionItem(stack) }

func IsLingeringPotionItem(stack world.ItemStack) bool { return itemmeta.IsLingeringPotionItem(stack) }

func IsMilkBucketItem(stack world.ItemStack) bool { return itemmeta.IsMilkBucketItem(stack) }

func IsPotionOrTippedArrowItem(stack world.ItemStack) bool {
	return itemmeta.IsPotionOrTippedArrowItem(stack)
}

func EncodePotionContentsComponent(w *protocol.Writer, pc PotionContentsComponent) {
	itemmeta.EncodePotionContentsComponent(w, pc)
}

func DecodePotionContentsComponent(r *protocol.Reader) (PotionContentsComponent, error) {
	return itemmeta.DecodePotionContentsComponent(r)
}

func EncodeSlotWithPotionContents(w *protocol.Writer, stack world.ItemStack, potionID string) {
	itemmeta.EncodeSlotWithPotionContents(w, stack, potionID)
}

func DecodeSlotWithPotionContents(r *protocol.Reader) (world.ItemStack, PotionContentsComponent, error) {
	return itemmeta.DecodeSlotWithPotionContents(r)
}

func encodeContainerSetSlotWithPotion(containerID, stateID int32, slot int, stack world.ItemStack, potionID string) []byte {
	w := protocol.NewWriter(32)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(int16(slot)))
	if IsPotionOrTippedArrowItem(stack) {
		EncodeSlotWithPotionContents(w, stack, potionID)
	} else {
		writeContainerItemStack(w, stack)
	}
	return w.Bytes()
}

// MatchTippedArrowRecipe implements vanilla 26.1.2 TippedArrowRecipe:
//   - 3x3 crafting grid (len(grid) == 9)
//   - Slots 0, 1, 2, 3, 5, 6, 7, 8 must each contain minecraft:arrow
//   - Center slot 4 must contain minecraft:lingering_potion
//   - Produces 8x minecraft:tipped_arrow inheriting the lingering potion's PotionType.
func MatchTippedArrowRecipe(grid []world.ItemStack, centerPotionType string) (world.ItemStack, string, bool) {
	if len(grid) != 9 {
		return world.ItemStack{}, "", false
	}
	if grid[4].IsEmpty() || grid[4].ResolvedID() != "minecraft:lingering_potion" {
		return world.ItemStack{}, "", false
	}
	for i := 0; i < 9; i++ {
		if i == 4 {
			continue
		}
		if grid[i].IsEmpty() || grid[i].ResolvedID() != "minecraft:arrow" {
			return world.ItemStack{}, "", false
		}
	}
	pot := canonicalPotionID(centerPotionType)
	if pot == "" {
		pot = PotionWater
	}
	return world.NewNamedItemStack("minecraft:tipped_arrow", 8), pot, true
}

type serverDroppedPotionTracker struct {
	mu      sync.Mutex
	potions map[int32]string
}

func (s *Server) droppedPotionTracker() *serverDroppedPotionTracker {
	if s == nil {
		return nil
	}
	return loadOrInitCore(&s.worldManagers.droppedPotions, func() *serverDroppedPotionTracker {
		return &serverDroppedPotionTracker{
			potions: make(map[int32]string),
		}
	})
}

// AssociateDroppedPotionEntity records the canonical potion ID (e.g. "minecraft:poison")
// for a spawned potion or tipped_arrow item entity so picking it up restores its PotionType.
func (s *Server) AssociateDroppedPotionEntity(itemEntityID int32, potionID string) {
	if s == nil || itemEntityID <= 0 || potionID == "" {
		return
	}
	tr := s.droppedPotionTracker()
	tr.mu.Lock()
	tr.potions[itemEntityID] = canonicalPotionID(potionID)
	tr.mu.Unlock()
}

// DroppedPotionEntityType returns the canonical potion ID associated with a
// dropped potion or tipped_arrow item entity, if any.
func (s *Server) DroppedPotionEntityType(itemEntityID int32) (string, bool) {
	if s == nil || itemEntityID <= 0 {
		return "", false
	}
	tr := s.droppedPotionTracker()
	tr.mu.Lock()
	pot, ok := tr.potions[itemEntityID]
	tr.mu.Unlock()
	return pot, ok
}

// TakeDroppedPotionEntityType removes and returns the canonical potion ID
// associated with a dropped potion or tipped_arrow item entity, if any.
func (s *Server) TakeDroppedPotionEntityType(itemEntityID int32) (string, bool) {
	if s == nil || itemEntityID <= 0 {
		return "", false
	}
	tr := s.droppedPotionTracker()
	tr.mu.Lock()
	pot, ok := tr.potions[itemEntityID]
	if ok {
		delete(tr.potions, itemEntityID)
	}
	tr.mu.Unlock()
	return pot, ok
}

type playerPotionMetaTracker struct {
	mu          sync.Mutex
	invPotions  [world.PlayerInventorySlots]string
	carriedType string
}

var playerPotionMetas sync.Map // map[*PlayerSession]*playerPotionMetaTracker

func getPotionMetaTracker(session *PlayerSession) *playerPotionMetaTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerPotionMetas.Load(session); ok {
		return v.(*playerPotionMetaTracker)
	}
	actual, _ := playerPotionMetas.LoadOrStore(session, &playerPotionMetaTracker{})
	return actual.(*playerPotionMetaTracker)
}

// GetSlotPotionType returns the canonical potion ID (e.g. "minecraft:healing")
// stored on player inventory slot (0..45) for a potion or tipped_arrow item.
// With no explicit type set, it defaults to "minecraft:water".
func GetSlotPotionType(session *PlayerSession, slot int) string {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return ""
	}
	st := session.InventorySlot(slot)
	if !IsPotionOrTippedArrowItem(st) {
		return ""
	}
	tr := getPotionMetaTracker(session)
	tr.mu.Lock()
	raw := tr.invPotions[slot]
	tr.mu.Unlock()
	if raw == "" {
		return PotionWater
	}
	return canonicalPotionID(raw)
}

// SetSlotPotionType sets the canonical potion ID associated with player
// inventory slot (0..45).
func SetSlotPotionType(session *PlayerSession, slot int, potionID string) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getPotionMetaTracker(session)
	tr.mu.Lock()
	if potionID == "" {
		tr.invPotions[slot] = ""
	} else {
		tr.invPotions[slot] = canonicalPotionID(potionID)
	}
	tr.mu.Unlock()
}

func getCarriedPotionTypeForStack(session *PlayerSession, carried world.ItemStack) string {
	if session == nil || !IsPotionOrTippedArrowItem(carried) {
		return ""
	}
	tr := getPotionMetaTracker(session)
	tr.mu.Lock()
	raw := tr.carriedType
	tr.mu.Unlock()
	if raw == "" {
		return PotionWater
	}
	return canonicalPotionID(raw)
}

// GetCarriedPotionType returns the canonical potion ID for the potion or
// tipped_arrow on the player's cursor.
func GetCarriedPotionType(session *PlayerSession) string {
	if session == nil {
		return ""
	}
	return getCarriedPotionTypeForStack(session, session.CarriedItem())
}

// SetCarriedPotionType sets the canonical potion ID for the potion on the
// player's cursor.
func SetCarriedPotionType(session *PlayerSession, potionID string) {
	if session == nil {
		return
	}
	tr := getPotionMetaTracker(session)
	tr.mu.Lock()
	if potionID == "" {
		tr.carriedType = ""
	} else {
		tr.carriedType = canonicalPotionID(potionID)
	}
	tr.mu.Unlock()
}

// --- Drinking Potions & Milk Bucket ---

// DrinkPotion consumes the drinkable minecraft:potion in session's specified
// hand (HandMain or HandOffHand), applies all status effects of its potion
// type, replaces the bottle with minecraft:glass_bottle in survival/adventure
// mode, and fires advancement triggers.
func (s *Server) DrinkPotion(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if !IsDrinkablePotionItem(stack) {
		return false
	}
	potionID := GetSlotPotionType(session, slot)
	if potionID == "" {
		potionID = PotionWater
	}

	effects := PotionEffects(potionID)
	for _, eff := range effects {
		s.ApplyPlayerEffect(session, eff)
	}

	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundGenericDrink, SoundSourcePlayers, snap.X, snap.Y, snap.Z, 0.5, 0.9, 0))

	s.consumeBeverageContainer(session, slot, stack, "minecraft:glass_bottle")
	s.TriggerConsumeItem(session, stack)
	return true
}

// DrinkPotionByType applies the effects of potionID directly to session (as if
// drunk from a bottle) and fires the consume_item advancement trigger.
func (s *Server) DrinkPotionByType(session *PlayerSession, potionID string) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	def, ok := PotionByID(potionID)
	if !ok {
		return false
	}
	for _, eff := range def.Effects {
		s.ApplyPlayerEffect(session, eff)
	}
	s.TriggerConsumeItem(session, world.NewNamedItemStack("minecraft:potion", 1))
	return true
}

// DrinkMilkBucket consumes a minecraft:milk_bucket from session's specified
// hand, clears all active status effects on session, replaces the milk bucket
// with an empty minecraft:bucket in survival/adventure mode, and fires
// consume_item advancements. Returns the number of cleared effects (or >= 0
// when milk was successfully consumed).
func (s *Server) DrinkMilkBucket(session *PlayerSession, hand int32) (cleared int, consumed bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	slot, stack := session.handSlotAndStack(hand)
	if !IsMilkBucketItem(stack) {
		return 0, false
	}
	cleared = s.ClearPlayerEffects(session)
	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundGenericDrink, SoundSourcePlayers, snap.X, snap.Y, snap.Z, 0.5, 0.9, 0))
	s.consumeBeverageContainer(session, slot, stack, "minecraft:bucket")
	s.TriggerConsumeItem(session, stack)
	return cleared, true
}

// UsePotionOrMilkItem handles right-clicking (use_item) with a potion, milk
// bucket, splash potion, or lingering potion in the given hand.
func (s *Server) UsePotionOrMilkItem(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	_, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return false
	}
	switch stack.ResolvedID() {
	case "minecraft:potion":
		return s.DrinkPotion(session, hand)
	case "minecraft:milk_bucket":
		_, ok := s.DrinkMilkBucket(session, hand)
		return ok
	case "minecraft:splash_potion":
		return s.ThrowSplashPotion(session, hand)
	case "minecraft:lingering_potion":
		_, ok := s.ThrowLingeringPotion(session, hand)
		return ok
	case "minecraft:ominous_bottle":
		return s.DrinkOminousBottle(session, hand)
	default:
		return false
	}
}

func (s *Server) consumeBeverageContainer(session *PlayerSession, slot int, stack world.ItemStack, remainderItem string) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	snap := session.Snapshot()
	if snap.GameMode != GameModeCreative {
		remCount := stack.Count - 1
		remainderStack := world.NewNamedItemStack(remainderItem, 1)
		if remCount <= 0 {
			SetSlotPotionType(session, slot, "")
			session.SetInventorySlot(slot, remainderStack)
		} else {
			session.SetInventorySlot(slot, world.NewItemStack(stack.ResolvedItemID(), remCount))
			added, _ := session.AddItemToInventory(remainderStack)
			if added < 1 && s != nil {
				s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, remainderStack)
			}
		}
	}
	if session.send != nil {
		_ = session.send(protocol.PlayEntityEvent, EncodeEntityEventPacket(session.EntityID, EntityEventUseItemComplete))
		stateID := session.NextContainerStateID()
		updated := session.InventorySlot(slot)
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithPotion(0, stateID, slot, updated, GetSlotPotionType(session, slot)))
	}
}

// --- Splash Potions ---

// ThrowSplashPotion consumes one minecraft:splash_potion from session's hand
// and splashes its effects around the player's position.
func (s *Server) ThrowSplashPotion(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if !IsSplashPotionItem(stack) {
		return false
	}
	potionID := GetSlotPotionType(session, slot)
	if potionID == "" {
		potionID = PotionWater
	}
	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundSplashPotionThrow, SoundSourcePlayers, snap.X, snap.Y, snap.Z, 0.5, 0.4, 0))
	s.consumeThrownPotionSlot(session, slot, stack)
	s.ApplySplashPotionAt(snap.Dimension, snap.X, snap.Y, snap.Z, potionID, session.EntityID)
	return true
}

func (s *Server) broadcastPotionBreakEffect(dim string, x, y, z float64, potionID string) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	cx := int32(bx >> 4)
	cz := int32(bz >> 4)

	evID := LevelEventParticlesSpellPotionBreak
	if PotionHasInstantEffect(potionID) {
		evID = LevelEventParticlesInstantPotionBreak
	}
	color := PotionColor(potionID)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlayLevelEventCB,
		EncodeLevelEventPacket(evID, bx, by, bz, color, false))
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundSplashPotionBreak, SoundSourceNeutral, x, y, z, 1.0, 1.0, 0))
}

// ApplySplashPotionAt applies a splash potion detonation at (x, y, z) in dim
// with vanilla's 4.0-block radius and distance attenuation (1.0 - dist/4.0).
// If directHitEntityID > 0, that entity receives full scale (1.0).
func (s *Server) ApplySplashPotionAt(dim string, x, y, z float64, potionID string, directHitEntityID int32) int {
	if s == nil {
		return 0
	}
	dim = world.NormalizeDimension(dim)
	potionID = canonicalPotionID(potionID)
	s.broadcastPotionBreakEffect(dim, x, y, z, potionID)
	effects := PotionEffects(potionID)
	affected := 0

	// Water splash potion damages water-sensitive mobs (blaze, enderman) and extinguishes burning entities/players.
	if len(effects) == 0 && (potionID == PotionWater || potionID == PotionMundane || potionID == PotionThick || potionID == PotionAwkward) {
		s.playersMu.RLock()
		players := make([]*PlayerSession, 0, len(s.players))
		for _, p := range s.players {
			players = append(players, p)
		}
		s.playersMu.RUnlock()
		for _, p := range players {
			if p == nil || p.IsDead() {
				continue
			}
			ps := p.Snapshot()
			if world.NormalizeDimension(ps.Dimension) != dim {
				continue
			}
			dist := math.Sqrt((ps.X-x)*(ps.X-x) + (ps.Y-y)*(ps.Y-y) + (ps.Z-z)*(ps.Z-z))
			if dist <= SplashPotionRadius && s.IsPlayerOnFire(p) {
				s.SetPlayerFireTicks(p, 0)
				affected++
			}
		}

		if s.entities != nil {
			cx := int32(int64(math.Floor(x)) >> 4)
			cz := int32(int64(math.Floor(z)) >> 4)
			ents := s.entities.AppendInChunkRange(nil, cx, cz, 1)
			for i := range ents {
				ent := &ents[i]
				if ent.EffectiveDimension() != dim || ent.IsItem() || ent.IsExperienceOrb() {
					continue
				}
				dist := math.Sqrt((ent.X-x)*(ent.X-x) + (ent.Y-y)*(ent.Y-y) + (ent.Z-z)*(ent.Z-z))
				if dist <= SplashPotionRadius {
					if s.IsEntityOnFire(ent.ID) {
						s.SetEntityFireTicks(ent.ID, 0)
						affected++
					}
					if isWaterSensitiveMob(ent.TypeName) {
						if canonicalResourceName(ent.TypeName) == MobTypeEnderman {
							if dealt, _ := s.OnWaterSplashHitEnderman(ent.ID, nil); dealt > 0 {
								affected++
							}
						} else if live := s.entities.Get(ent.ID); live != nil {
							s.damageOrKillMobFromEffect(live, WaterSplashSensitiveDamage)
							affected++
						}
					}
				}
			}
		}
		return affected
	}

	if len(effects) == 0 {
		return 0
	}

	// 1. Affect players within SplashPotionRadius (4.0 blocks).
	s.playersMu.RLock()
	players := make([]*PlayerSession, 0, len(s.players))
	for _, p := range s.players {
		players = append(players, p)
	}
	s.playersMu.RUnlock()

	for _, p := range players {
		if p == nil || p.IsDead() {
			continue
		}
		ps := p.Snapshot()
		if world.NormalizeDimension(ps.Dimension) != dim {
			continue
		}
		dist := math.Sqrt((ps.X-x)*(ps.X-x) + (ps.Y-y)*(ps.Y-y) + (ps.Z-z)*(ps.Z-z))
		if dist > SplashPotionRadius {
			continue
		}
		scale := 1.0 - dist/SplashPotionRadius
		if p.EntityID == directHitEntityID {
			scale = 1.0
		}
		if scale <= 0 {
			continue
		}
		appliedAny := false
		for _, eff := range effects {
			if s.ApplyPlayerEffectScaled(p, eff, scale) {
				appliedAny = true
			}
		}
		if appliedAny {
			affected++
		}
	}

	// 2. Affect living non-player entities within SplashPotionRadius (4.0 blocks).
	if s.entities != nil {
		cx := int32(int64(math.Floor(x)) >> 4)
		cz := int32(int64(math.Floor(z)) >> 4)
		ents := s.entities.AppendInChunkRange(nil, cx, cz, 1)
		for i := range ents {
			ent := &ents[i]
			if ent.EffectiveDimension() != dim || ent.IsItem() || ent.IsExperienceOrb() {
				continue
			}
			dist := math.Sqrt((ent.X-x)*(ent.X-x) + (ent.Y-y)*(ent.Y-y) + (ent.Z-z)*(ent.Z-z))
			if dist > SplashPotionRadius {
				continue
			}
			scale := 1.0 - dist/SplashPotionRadius
			if ent.ID == directHitEntityID {
				scale = 1.0
			}
			if scale <= 0 {
				continue
			}
			appliedAny := false
			for _, eff := range effects {
				if s.ApplyEntityEffectScaled(ent.ID, eff, scale) {
					appliedAny = true
				}
			}
			if appliedAny {
				affected++
			}
		}
	}

	return affected
}

func isWaterSensitiveMob(typeName string) bool {
	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(typeName)), "minecraft:") {
	case "blaze", "enderman", "snow_golem", "strider":
		return true
	default:
		return false
	}
}

func (s *Server) consumeThrownPotionSlot(session *PlayerSession, slot int, stack world.ItemStack) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	if session.Snapshot().GameMode != GameModeCreative {
		rem := stack.Count - 1
		if rem <= 0 {
			SetSlotPotionType(session, slot, "")
			session.SetInventorySlot(slot, world.ItemStack{})
		} else {
			session.SetInventorySlot(slot, world.NewItemStack(stack.ResolvedItemID(), rem))
		}
	}
	if session.send != nil {
		stateID := session.NextContainerStateID()
		updated := session.InventorySlot(slot)
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithPotion(0, stateID, slot, updated, GetSlotPotionType(session, slot)))
	}
}

// --- Lingering Potion Area Effect Clouds ---

// LingeringPotionCloud represents an active area_effect_cloud spawned by a
// lingering potion.
type LingeringPotionCloud struct {
	ID            int32
	Dimension     string
	X, Y, Z       float64
	PotionID      string
	Effects       []StatusEffectInstance
	Radius        float32
	RadiusPerTick float32
	RadiusOnUse   float32
	Age           int32
	Duration      int32
	WaitTime      int32
	victimNextUse map[int32]int32
}

// Clone returns a deep copy of c.
func (c LingeringPotionCloud) Clone() LingeringPotionCloud {
	cp := c
	if len(c.Effects) > 0 {
		cp.Effects = make([]StatusEffectInstance, len(c.Effects))
		for i, e := range c.Effects {
			cp.Effects[i] = e.Clone()
		}
	}
	if len(c.victimNextUse) > 0 {
		cp.victimNextUse = make(map[int32]int32, len(c.victimNextUse))
		for k, v := range c.victimNextUse {
			cp.victimNextUse[k] = v
		}
	}
	return cp
}

type serverLingeringCloudState struct {
	mu     sync.Mutex
	nextID int32
	clouds map[int32]*LingeringPotionCloud
}

type dueLingeringCloud struct {
	id            int32
	dimension     string
	x, y, z       float64
	radiusSq      float64
	effects       []StatusEffectInstance
	cooldownStart int
	cooldownEnd   int
}

type lingeringPlayerPos struct {
	dim     string
	x, y, z float64
}

type lingeringTickScratch struct {
	due         []dueLingeringCloud
	cooldownIDs []int32
	players     []*PlayerSession
	playerPos   []lingeringPlayerPos
	entities    []world.Entity
}

var lingeringTickScratchPool = sync.Pool{
	New: func() any {
		return &lingeringTickScratch{
			due:         make([]dueLingeringCloud, 0, 8),
			cooldownIDs: make([]int32, 0, 16),
			players:     make([]*PlayerSession, 0, 16),
			playerPos:   make([]lingeringPlayerPos, 0, 16),
			entities:    make([]world.Entity, 0, 64),
		}
	},
}

func (s *Server) peekLingeringCloudState() *serverLingeringCloudState {
	if s == nil {
		return nil
	}
	return s.worldManagers.lingeringClouds.Load()
}

func (s *Server) lingeringCloudState() *serverLingeringCloudState {
	if s == nil {
		return &serverLingeringCloudState{
			clouds: make(map[int32]*LingeringPotionCloud),
		}
	}
	return loadOrInitCore(&s.worldManagers.lingeringClouds, func() *serverLingeringCloudState {
		return &serverLingeringCloudState{
			clouds: make(map[int32]*LingeringPotionCloud),
		}
	})
}

// ThrowLingeringPotion consumes one minecraft:lingering_potion from session's
// hand and spawns a lingering area effect cloud at the player's position.
func (s *Server) ThrowLingeringPotion(session *PlayerSession, hand int32) (int32, bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	slot, stack := session.handSlotAndStack(hand)
	if !IsLingeringPotionItem(stack) {
		return 0, false
	}
	potionID := GetSlotPotionType(session, slot)
	if potionID == "" {
		potionID = PotionWater
	}
	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundLingeringPotionThrow, SoundSourcePlayers, snap.X, snap.Y, snap.Z, 0.5, 0.4, 0))
	s.consumeThrownPotionSlot(session, slot, stack)
	cloudID := s.SpawnLingeringPotionCloud(snap.Dimension, snap.X, snap.Y, snap.Z, potionID)
	return cloudID, cloudID > 0
}

// SpawnLingeringPotionCloud spawns a vanilla 26.1.2 lingering potion cloud at
// (x, y, z) in dim and returns its cloud ID.
func (s *Server) SpawnLingeringPotionCloud(dim string, x, y, z float64, potionID string) int32 {
	if s == nil {
		return 0
	}
	dim = world.NormalizeDimension(dim)
	potionID = canonicalPotionID(potionID)
	s.broadcastPotionBreakEffect(dim, x, y, z, potionID)
	effects := PotionEffects(potionID)

	st := s.lingeringCloudState()
	st.mu.Lock()
	st.nextID++
	id := st.nextID
	cloud := &LingeringPotionCloud{
		ID:            id,
		Dimension:     dim,
		X:             x,
		Y:             y,
		Z:             z,
		PotionID:      potionID,
		Effects:       effects,
		Radius:        LingeringCloudInitialRadius,
		RadiusPerTick: -LingeringCloudInitialRadius / float32(LingeringCloudDefaultDuration),
		RadiusOnUse:   LingeringCloudRadiusOnUse,
		Age:           0,
		Duration:      LingeringCloudDefaultDuration,
		WaitTime:      LingeringCloudWaitTime,
		victimNextUse: make(map[int32]int32),
	}
	st.clouds[id] = cloud
	st.mu.Unlock()
	return id
}

// ActiveLingeringClouds returns snapshots of all currently active lingering
// potion clouds sorted by ID.
func (s *Server) ActiveLingeringClouds() []LingeringPotionCloud {
	if s == nil {
		return nil
	}
	st := s.lingeringCloudState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.clouds) == 0 {
		return nil
	}
	out := make([]LingeringPotionCloud, 0, len(st.clouds))
	for _, c := range st.clouds {
		out = append(out, c.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// TickLingeringClouds advances all active lingering potion clouds by one tick:
// shrinking radius, applying 0.25x duration / 0.5x instant potency to entities
// inside the cloud after WaitTime, and removing expired clouds.
func (s *Server) TickLingeringClouds() int {
	if s == nil {
		return 0
	}
	st := s.peekLingeringCloudState()
	if st == nil {
		return 0
	}
	st.mu.Lock()
	if len(st.clouds) == 0 {
		st.mu.Unlock()
		return 0
	}

	var scratch *lingeringTickScratch
	for id, c := range st.clouds {
		if c == nil {
			delete(st.clouds, id)
			continue
		}
		c.Age++
		if c.Age >= c.WaitTime+c.Duration {
			delete(st.clouds, id)
			continue
		}
		if c.RadiusPerTick != 0 {
			c.Radius += c.RadiusPerTick
			if c.Radius < LingeringCloudMinRadius {
				delete(st.clouds, id)
				continue
			}
		}
		if c.Age < c.WaitTime || len(c.Effects) == 0 {
			continue
		}
		// Clean up expired victim cooldowns.
		if len(c.victimNextUse) > 0 {
			for vid, due := range c.victimNextUse {
				if c.Age >= due {
					delete(c.victimNextUse, vid)
				}
			}
		}
		// Check every 5 ticks matching AreaEffectCloud.serverTick.
		if c.Age%5 != 0 {
			continue
		}
		if scratch == nil {
			scratch = lingeringTickScratchPool.Get().(*lingeringTickScratch)
			scratch.due = scratch.due[:0]
			scratch.cooldownIDs = scratch.cooldownIDs[:0]
		}
		cdStart := len(scratch.cooldownIDs)
		for vid := range c.victimNextUse {
			scratch.cooldownIDs = append(scratch.cooldownIDs, vid)
		}
		scratch.due = append(scratch.due, dueLingeringCloud{
			id:            id,
			dimension:     c.Dimension,
			x:             c.X,
			y:             c.Y,
			z:             c.Z,
			radiusSq:      float64(c.Radius * c.Radius),
			effects:       c.Effects,
			cooldownStart: cdStart,
			cooldownEnd:   len(scratch.cooldownIDs),
		})
	}
	st.mu.Unlock()

	if scratch == nil {
		return 0
	}
	defer func() {
		clear(scratch.due)
		scratch.due = scratch.due[:0]
		scratch.cooldownIDs = scratch.cooldownIDs[:0]
		clear(scratch.players)
		scratch.players = scratch.players[:0]
		clear(scratch.playerPos)
		scratch.playerPos = scratch.playerPos[:0]
		clear(scratch.entities)
		scratch.entities = scratch.entities[:0]
		lingeringTickScratchPool.Put(scratch)
	}()

	if len(scratch.due) > 1 {
		slices.SortFunc(scratch.due, func(a, b dueLingeringCloud) int {
			if a.id < b.id {
				return -1
			}
			if a.id > b.id {
				return 1
			}
			return 0
		})
	}

	// Snapshot players once across all due clouds for this tick without copying 46-slot inventories.
	players := scratch.players[:0]
	s.playersMu.RLock()
	for _, p := range s.players {
		if p != nil {
			players = append(players, p)
		}
	}
	s.playersMu.RUnlock()
	scratch.players = players

	playerPos := scratch.playerPos[:0]
	for _, p := range players {
		if p.IsDead() {
			playerPos = append(playerPos, lingeringPlayerPos{})
			continue
		}
		p.mu.RLock()
		px, py, pz := p.position[0], p.position[1], p.position[2]
		p.mu.RUnlock()
		playerPos = append(playerPos, lingeringPlayerPos{
			dim: p.Dimension(),
			x:   px,
			y:   py,
			z:   pz,
		})
	}
	scratch.playerPos = playerPos

	appliedCount := 0
	for i := range scratch.due {
		cloud := &scratch.due[i]
		cooldowns := scratch.cooldownIDs[cloud.cooldownStart:cloud.cooldownEnd]

		// Find players inside the horizontal radius and vertical bounds.
		for pi, p := range players {
			if p.IsDead() {
				continue
			}
			ps := &playerPos[pi]
			if ps.dim != cloud.dimension {
				continue
			}
			dx := ps.x - cloud.x
			dz := ps.z - cloud.z
			dy := ps.y - cloud.y
			if dx*dx+dz*dz > cloud.radiusSq || dy < -1.0 || dy > 2.0 {
				continue
			}
			if len(cooldowns) > 0 && slices.Contains(cooldowns, p.EntityID) {
				continue
			}

			victimHit := false
			for _, eff := range cloud.effects {
				def, valid := MobEffectByID(eff.ID)
				if !valid {
					continue
				}
				if def.Instantaneous {
					// Lingering clouds apply instant effects at 0.5x potency.
					if s.ApplyPlayerEffectScaled(p, eff, 0.5) {
						victimHit = true
					}
				} else {
					// Lingering clouds apply timed effects at 1/4 duration.
					lingeringEff := eff.Clone()
					lingeringEff.Duration = eff.Duration / 4
					if lingeringEff.Duration > 0 && s.ApplyPlayerEffect(p, lingeringEff) {
						victimHit = true
					}
				}
			}

			if victimHit {
				appliedCount++
				st.mu.Lock()
				if live, exists := st.clouds[cloud.id]; exists {
					live.victimNextUse[p.EntityID] = live.Age + LingeringCloudReapplyDelayTicks
					if live.RadiusOnUse != 0 {
						live.Radius += live.RadiusOnUse
						if live.Radius < LingeringCloudMinRadius {
							delete(st.clouds, cloud.id)
						}
					}
				}
				st.mu.Unlock()
			}
		}

		// Also affect living non-player entities inside the lingering cloud.
		if s.entities != nil {
			cx := int32(int64(math.Floor(cloud.x)) >> 4)
			cz := int32(int64(math.Floor(cloud.z)) >> 4)
			ents := s.entities.AppendInChunkRange(scratch.entities[:0], cx, cz, 1)
			scratch.entities = ents
			for ei := range ents {
				ent := &ents[ei]
				if ent.EffectiveDimension() != cloud.dimension || ent.IsItem() || ent.IsExperienceOrb() {
					continue
				}
				dx := ent.X - cloud.x
				dz := ent.Z - cloud.z
				dy := ent.Y - cloud.y
				if dx*dx+dz*dz > cloud.radiusSq || dy < -1.0 || dy > 2.0 {
					continue
				}
				if len(cooldowns) > 0 && slices.Contains(cooldowns, ent.ID) {
					continue
				}

				victimHit := false
				for _, eff := range cloud.effects {
					def, valid := MobEffectByID(eff.ID)
					if !valid {
						continue
					}
					if def.Instantaneous {
						if s.ApplyEntityEffectScaled(ent.ID, eff, 0.5) {
							victimHit = true
						}
					} else {
						lingeringEff := eff.Clone()
						lingeringEff.Duration = eff.Duration / 4
						if lingeringEff.Duration > 0 && s.ApplyEntityEffectScaled(ent.ID, lingeringEff, 1.0) {
							victimHit = true
						}
					}
				}

				if victimHit {
					appliedCount++
					st.mu.Lock()
					if live, exists := st.clouds[cloud.id]; exists {
						live.victimNextUse[ent.ID] = live.Age + LingeringCloudReapplyDelayTicks
						if live.RadiusOnUse != 0 {
							live.Radius += live.RadiusOnUse
							if live.Radius < LingeringCloudMinRadius {
								delete(st.clouds, cloud.id)
							}
						}
					}
					st.mu.Unlock()
				}
			}
		}
	}
	return appliedCount
}

// --- Player Potion Metadata NBT Persistence ---

// SavePotionMetaToPlayerCompound writes non-empty slot potion types onto a
// playerdata root NBT compound under "SlotPotions".
func SavePotionMetaToPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	var elems []nbt.Tag
	for slot := 0; slot < world.PlayerInventorySlots; slot++ {
		st := session.InventorySlot(slot)
		if !IsPotionOrTippedArrowItem(st) {
			continue
		}
		pType := GetSlotPotionType(session, slot)
		if pType == "" {
			continue
		}
		entry := nbt.NewCompound().
			Set("Slot", nbt.Byte(slot)).
			Set("Potion", nbt.String(pType))
		elems = append(elems, entry)
	}
	if len(elems) > 0 {
		root.Set("SlotPotions", nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  elems,
		})
	}
}

// LoadPotionMetaFromPlayerCompound restores per-slot potion types from a
// playerdata root NBT compound.
func LoadPotionMetaFromPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	tag, ok := root.Get("SlotPotions")
	if !ok {
		return
	}
	var elems []nbt.Tag
	switch v := tag.(type) {
	case nbt.List:
		elems = v.Elems
	case *nbt.List:
		if v != nil {
			elems = v.Elems
		}
	default:
		return
	}
	for _, elem := range elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok {
			continue
		}
		slotTag, ok1 := comp.Get("Slot")
		potTag, ok2 := comp.Get("Potion")
		if !ok1 || !ok2 {
			continue
		}
		sb, ok1 := slotTag.(nbt.Byte)
		ps, ok2 := potTag.(nbt.String)
		if !ok1 || !ok2 {
			continue
		}
		slot := int(uint8(sb))
		if slot >= 0 && slot < world.PlayerInventorySlots {
			SetSlotPotionType(session, slot, string(ps))
		}
	}
}
