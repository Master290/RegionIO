package server

import (
	"math"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Vanilla 26.1.2 Bow, Crossbow, Trident, Arrow, and Shield constants.
const (
	BowItemID           = "minecraft:bow"
	TridentItemID       = "minecraft:trident"
	ShieldItemID        = "minecraft:shield"
	SpectralArrowItemID = "minecraft:spectral_arrow"
	TippedArrowItemID   = "minecraft:tipped_arrow"

	EntityTypeTrident = "minecraft:trident"

	// Bow & Arrow parameters.
	BowFullChargeTicks   int     = 20
	BowMinChargePower    float32 = 0.1
	BowMaxArrowVelocity  float64 = 3.0
	BowDefaultInaccuracy float64 = 1.0
	ArrowBaseDamage      float64 = 2.0
	FlameArrowFireTicks  int     = 2000 // 100s burning arrow
	FlameTargetFireTicks int     = 100  // 5s target ignition
	PunchKnockbackPerLvl float64 = 0.6
	SpectralGlowingTicks int32   = 200 // 10s Glowing

	// Crossbow parameters.
	CrossbowBaseChargeTicks   int     = 25
	CrossbowQuickChargeStep   int     = 5
	CrossbowArrowBaseDamage   float32 = 9.0
	CrossbowMultishotAngleDeg float32 = 10.0

	// Trident parameters.
	TridentMinChargeTicks      int     = 10
	TridentThrownBaseDamage    float32 = 8.0
	TridentMeleeBaseDamage     float32 = 9.0
	TridentThrowVelocity       float64 = 2.5
	TridentImpalingBonusPerLvl float32 = 2.5
	TridentRiptideSpinTicks    int     = 20
	TridentLoyaltyReturnStep   float64 = 0.65
	ChannelingLightningDamage  float32 = 5.0

	// Shield parameters.
	EntityEventShieldBlock          byte    = 29
	EntityEventShieldDisabled       byte    = 30
	ShieldDurabilityDamageThreshold float32 = 3.0
	ShieldAxeDisableTicks           int     = 100 // 5.0s at 20 TPS
)

// ArrowPickupRule mirrors vanilla AbstractArrow.Pickup.
type ArrowPickupRule uint8

const (
	ArrowPickupDisallowed ArrowPickupRule = iota
	ArrowPickupAllowed
	ArrowPickupCreativeOnly
)

// GroundedArrowState tracks a shot arrow (or spectral/tipped arrow) that has
// embedded into a block and can be picked up by players.
type GroundedArrowState struct {
	EntityID   int32
	Dimension  string
	X, Y, Z    float64
	Stack      world.ItemStack
	PotionType string
	PickupRule ArrowPickupRule
	OwnerID    int32
	AgeTicks   int
}

// ThrownTridentState tracks an in-flight, grounded, or Loyalty-returning
// `minecraft:trident` entity thrown by a player.
type ThrownTridentState struct {
	EntityID      int32
	Owner         *PlayerSession
	Dimension     string
	X, Y, Z       float64
	VX, VY, VZ    float64
	Stack         world.ItemStack
	Meta          ItemMeta
	OriginalSlot  int
	LoyaltyLevel  int
	Channeling    bool
	ImpalingLevel int
	Grounded      bool
	Returning     bool
	DealtDamage   bool
	ReturnTicks   int
}

type playerRangedDrawState struct {
	mu              sync.Mutex
	active          bool
	weapon          string
	hand            int32
	slot            int
	drawTicks       int
	explicitlyTimed bool
	riptideTicks    int
	riptideImpaling int
}

type rangedWeaponsManager struct {
	mu       sync.Mutex
	arrows   map[int32]*GroundedArrowState
	tridents map[int32]*ThrownTridentState
	players  map[*PlayerSession]*playerRangedDrawState
}

var serverRangedManagers sync.Map // map[*Server]*rangedWeaponsManager

func (s *Server) rangedManager() *rangedWeaponsManager {
	if s == nil {
		return nil
	}
	if v, ok := serverRangedManagers.Load(s); ok {
		return v.(*rangedWeaponsManager)
	}
	mgr := &rangedWeaponsManager{
		arrows:   make(map[int32]*GroundedArrowState),
		tridents: make(map[int32]*ThrownTridentState),
		players:  make(map[*PlayerSession]*playerRangedDrawState),
	}
	actual, _ := serverRangedManagers.LoadOrStore(s, mgr)
	return actual.(*rangedWeaponsManager)
}

func (s *Server) playerDrawState(session *PlayerSession) *playerRangedDrawState {
	if s == nil || session == nil {
		return nil
	}
	mgr := s.rangedManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.players[session]
	if st == nil {
		st = &playerRangedDrawState{}
		mgr.players[session] = st
	}
	return st
}

// ComputeProjectileShootVector computes the 3D launch velocity vector for a
// projectile fired along (yaw, pitch) with speed `velocity` and Gaussian
// spread `inaccuracy` (when rng != nil).
func ComputeProjectileShootVector(yaw, pitch float32, velocity, inaccuracy float64, rng *rand.Rand) (vx, vy, vz float64) {
	lx, ly, lz := ElytraLookVector(yaw, pitch)
	if rng != nil && inaccuracy > 0 {
		const spreadScale = 0.007499999832361937
		lx += rng.NormFloat64() * spreadScale * inaccuracy
		ly += rng.NormFloat64() * spreadScale * inaccuracy
		lz += rng.NormFloat64() * spreadScale * inaccuracy
	}
	mag := math.Sqrt(lx*lx + ly*ly + lz*lz)
	if mag > 1e-6 {
		lx /= mag
		ly /= mag
		lz /= mag
	}
	return lx * velocity, ly * velocity, lz * velocity
}

// StartDrawingRangedWeapon begins drawing/charging a `minecraft:bow`,
// `minecraft:trident`, or uncharged `minecraft:crossbow` in `hand`.
func (s *Server) StartDrawingRangedWeapon(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return false
	}
	itemID := canonicalItemName(stack.ResolvedID())
	if itemID != BowItemID && itemID != TridentItemID && itemID != CrossbowItemID {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false
	}
	if itemID == TridentItemID {
		meta := GetSlotItemMeta(session, slot)
		if meta.EnchantmentLevel("minecraft:riptide") > 0 && !s.CanUseRiptide(session) {
			return false
		}
	}
	if itemID == CrossbowItemID {
		if len(GetSlotChargedProjectiles(session, slot)) > 0 {
			return false
		}
		if ammoSlot, ammoStack := s.findCrossbowAmmo(session, hand); ammoSlot < 0 && ammoStack.IsEmpty() {
			return false
		}
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:item.crossbow.loading_start", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
	}

	st := getSurvivalState(session)
	if st != nil {
		st.mu.Lock()
		st.drawingWeapon = itemID
		st.drawingHand = hand
		st.mu.Unlock()
	}
	ds := s.playerDrawState(session)
	if ds != nil {
		ds.mu.Lock()
		ds.active = true
		ds.weapon = itemID
		ds.hand = hand
		ds.slot = slot
		ds.drawTicks = 0
		ds.explicitlyTimed = false
		ds.mu.Unlock()
	}
	return true
}

// SetWeaponDrawTicks sets the elapsed draw/charge ticks on session's active ranged weapon.
func (s *Server) SetWeaponDrawTicks(session *PlayerSession, ticks int) {
	ds := s.playerDrawState(session)
	if ds == nil {
		return
	}
	if ticks < 0 {
		ticks = 0
	}
	ds.mu.Lock()
	ds.drawTicks = ticks
	ds.explicitlyTimed = true
	ds.mu.Unlock()
}

// WeaponDrawTicks returns the elapsed draw/charge ticks on session's active ranged weapon.
func (s *Server) WeaponDrawTicks(session *PlayerSession) int {
	ds := s.playerDrawState(session)
	if ds == nil {
		return 0
	}
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.drawTicks
}

// TickRangedWeaponDraw increments session's active weapon draw counter by 1 tick
// and emits crossbow mid-charge / charge-complete sounds at the appropriate ticks.
func (s *Server) TickRangedWeaponDraw(session *PlayerSession) {
	if s == nil || session == nil || session.IsDead() {
		return
	}
	ds := s.playerDrawState(session)
	if ds == nil {
		return
	}
	ds.mu.Lock()
	if !ds.active {
		ds.mu.Unlock()
		return
	}
	hand := ds.hand
	weapon := ds.weapon
	ds.drawTicks++
	ticks := ds.drawTicks
	ds.explicitlyTimed = true
	ds.mu.Unlock()

	slot, curStack := session.handSlotAndStack(hand)
	if curStack.IsEmpty() || canonicalItemName(curStack.ResolvedID()) != weapon {
		ds.mu.Lock()
		ds.active = false
		ds.weapon = ""
		ds.drawTicks = 0
		ds.explicitlyTimed = false
		ds.mu.Unlock()
		return
	}

	if weapon == CrossbowItemID {
		meta := GetSlotItemMeta(session, slot)
		dur := CrossbowChargeDuration(meta.EnchantmentLevel("minecraft:quick_charge"))
		snap := session.Snapshot()
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		if dur > 0 && ticks == dur/2 {
			s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket("minecraft:item.crossbow.loading_middle", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
		}
	}
}

// GroundedArrowByID returns a copy of the GroundedArrowState for entityID if present.
func (s *Server) GroundedArrowByID(entityID int32) (GroundedArrowState, bool) {
	if s == nil || entityID <= 0 {
		return GroundedArrowState{}, false
	}
	mgr := s.rangedManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st, ok := mgr.arrows[entityID]
	if !ok || st == nil {
		return GroundedArrowState{}, false
	}
	return *st, true
}

// TryPickupGroundedProjectiles checks for nearby grounded arrows and non-loyalty
// tridents around session and picks them up according to vanilla pickup rules.
func (s *Server) TryPickupGroundedProjectiles(session *PlayerSession) int32 {
	if s == nil || session == nil || session.IsDead() {
		return 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return 0
	}
	playerDim := world.NormalizeDimension(snap.Dimension)
	mgr := s.rangedManager()

	var picked int32

	// 1. Check grounded arrows.
	mgr.mu.Lock()
	arrowIDs := make([]int32, 0, len(mgr.arrows))
	for id := range mgr.arrows {
		arrowIDs = append(arrowIDs, id)
	}
	mgr.mu.Unlock()

	for _, id := range arrowIDs {
		mgr.mu.Lock()
		st, ok := mgr.arrows[id]
		if !ok || st == nil {
			mgr.mu.Unlock()
			continue
		}
		arrowCopy := *st
		mgr.mu.Unlock()

		if arrowCopy.Dimension != playerDim || arrowCopy.PickupRule == ArrowPickupDisallowed {
			continue
		}
		if math.Abs(arrowCopy.X-snap.X) > ItemPickupHorizontalRadius ||
			math.Abs(arrowCopy.Z-snap.Z) > ItemPickupHorizontalRadius ||
			math.Abs(arrowCopy.Y-snap.Y) > ItemPickupVerticalRadius {
			continue
		}
		if arrowCopy.PickupRule == ArrowPickupCreativeOnly && snap.GameMode != GameModeCreative {
			continue
		}

		var changedSlots []int
		if arrowCopy.PickupRule == ArrowPickupAllowed {
			added, slots := session.AddItemToInventory(arrowCopy.Stack)
			if added <= 0 && snap.GameMode != GameModeCreative {
				continue
			}
			changedSlots = slots
			if arrowCopy.PotionType != "" {
				for _, sl := range changedSlots {
					SetSlotPotionType(session, sl, arrowCopy.PotionType)
				}
			}
		}

		mgr.mu.Lock()
		delete(mgr.arrows, id)
		mgr.mu.Unlock()

		picked++
		cx := int32(int64(math.Floor(arrowCopy.X)) >> 4)
		cz := int32(int64(math.Floor(arrowCopy.Z)) >> 4)
		s.BroadcastDimensionChunk(playerDim, cx, cz, protocol.PlayTakeItemEntity,
			EncodeTakeItemEntity(id, snap.EntityID, 1))
		if s.entities != nil {
			s.entities.Remove(id)
		}
		s.BroadcastDimensionChunk(playerDim, cx, cz, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{id}))

		if session.send != nil {
			for _, sl := range changedSlots {
				stID := session.NextContainerStateID()
				_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stID, sl, session.InventorySlot(sl)))
			}
		}
	}

	// 2. Check grounded non-Loyalty tridents owned by session.
	mgr.mu.Lock()
	tridentIDs := make([]int32, 0, len(mgr.tridents))
	for id, tr := range mgr.tridents {
		if tr != nil && tr.Grounded && !tr.Returning && tr.Owner == session {
			tridentIDs = append(tridentIDs, id)
		}
	}
	mgr.mu.Unlock()

	for _, id := range tridentIDs {
		mgr.mu.Lock()
		tr := mgr.tridents[id]
		if tr == nil || !tr.Grounded {
			mgr.mu.Unlock()
			continue
		}
		tx, ty, tz, tDim := tr.X, tr.Y, tr.Z, tr.Dimension
		mgr.mu.Unlock()

		if tDim != playerDim {
			continue
		}
		if math.Abs(tx-snap.X) > ItemPickupHorizontalRadius ||
			math.Abs(tz-snap.Z) > ItemPickupHorizontalRadius ||
			math.Abs(ty-snap.Y) > ItemPickupVerticalRadius {
			continue
		}
		if s.ReturnThrownTrident(id) {
			picked++
		}
	}

	return picked
}

// ---------------------------------------------------------------------------
// 4. Shield Mechanics (180° Block Angle, Axe Disable, Arrow Deflection, Durability)
// ---------------------------------------------------------------------------

// CanShieldBlockFrom reports whether a player at (playerX, playerZ) looking at
// horizontal angle `playerYaw` can block an attack or projectile originating from
// (sourceX, sourceZ) using a raised shield (front 180° horizontal hemisphere:
// dot product of horizontal vector to source with horizontal look vector > 0).
func CanShieldBlockFrom(playerX, playerZ float64, playerYaw float32, sourceX, sourceZ float64) bool {
	dx := sourceX - playerX
	dz := sourceZ - playerZ
	dist := math.Hypot(dx, dz)
	if dist < 1e-5 {
		return true
	}
	yawRad := float64(playerYaw) * (math.Pi / 180.0)
	lookX := -math.Sin(yawRad)
	lookZ := math.Cos(yawRad)
	return (dx*lookX + dz*lookZ) > 0.0
}

// IsAxeWeapon reports whether `itemID` is a vanilla axe capable of disabling a
// player's raised shield on a melee hit.
func IsAxeWeapon(itemID string) bool {
	switch canonicalItemName(itemID) {
	case "minecraft:wooden_axe",
		"minecraft:stone_axe",
		"minecraft:copper_axe",
		"minecraft:iron_axe",
		"minecraft:golden_axe",
		"minecraft:diamond_axe",
		"minecraft:netherite_axe":
		return true
	default:
		return false
	}
}

// IsAxeWieldingMob reports whether `mobType` wields an axe (or disables shields
// on melee strikes like Vindicator, Piglin Brute, and Warden).
func IsAxeWieldingMob(mobType string) bool {
	switch canonicalResourceName(mobType) {
	case MobTypeVindicator, MobTypePiglinBrute, MobTypeWarden:
		return true
	default:
		return false
	}
}

// ActiveShieldSlot returns the inventory slot (`36..44` or `45`) and stack of
// session's held `minecraft:shield` (preferring main hand, then offhand).
func ActiveShieldSlot(session *PlayerSession) (slot int, stack world.ItemStack, ok bool) {
	if session == nil {
		return -1, world.ItemStack{}, false
	}
	mainSlot, mainStack := session.handSlotAndStack(HandMain)
	if !mainStack.IsEmpty() && canonicalItemName(mainStack.ResolvedID()) == ShieldItemID {
		return mainSlot, mainStack, true
	}
	offSlot, offStack := session.handSlotAndStack(HandOffHand)
	if !offStack.IsEmpty() && canonicalItemName(offStack.ResolvedID()) == ShieldItemID {
		return offSlot, offStack, true
	}
	return -1, world.ItemStack{}, false
}

// DamageActiveShield applies vanilla shield durability wear when `blockedDamage >= 3.0`:
// `wear = 1 + int32(math.Floor(float64(blockedDamage)))`.
func (s *Server) DamageActiveShield(session *PlayerSession, blockedDamage float32) (wearApplied int32, broken bool) {
	if s == nil || session == nil || blockedDamage < ShieldDurabilityDamageThreshold {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode != GameModeSurvival && snap.GameMode != GameModeAdventure {
		return 0, false
	}
	shieldSlot, _, ok := ActiveShieldSlot(session)
	if !ok || shieldSlot < 0 {
		return 0, false
	}
	wear := int32(1 + math.Floor(float64(blockedDamage)))
	if wear <= 0 {
		return 0, false
	}
	broken = s.DamagePlayerItem(session, shieldSlot, wear)
	if broken {
		session.SetBlockingWithShield(false)
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:item.shield.break", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 0.9, 0))
	}
	return wear, broken
}

// DisableShieldWithAxe disables `session`'s raised shield for `ticks` (`100`
// ticks = 5.0s), sets the item cooldown on `"minecraft:shield"`, sends
// `PlayCooldown` (`0x18`) and `PlayEntityEvent` (`EntityEventShieldDisabled = 30`),
// and broadcasts `minecraft:item.shield.break`.
func (s *Server) DisableShieldWithAxe(session *PlayerSession, ticks int) {
	if s == nil || session == nil {
		return
	}
	if ticks <= 0 {
		ticks = ShieldAxeDisableTicks
	}
	s.DisablePlayerShield(session, ticks)
	session.SetItemCooldown(ShieldItemID, ticks)
	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(snap.EntityID, EntityEventShieldDisabled))
	if session.send != nil {
		_ = session.send(protocol.PlayCooldown, EncodeCooldownPacket(ShieldItemID, int32(ticks)))
	}
}

// TryBlockDamageWithShield checks whether `session`'s active shield blocks an
// incoming hit of `rawDamage` from `(sourceX, sourceZ)`:
//   - Requires `session.IsBlockingWithShield()`, shield not on cooldown, and `piercingLevel <= 0`
//   - When `hasSourcePos` is true, requires `CanShieldBlockFrom(playerX, playerZ, playerYaw, sourceX, sourceZ)`
//   - Applies shield durability wear (`1 + floor(rawDamage)` when `rawDamage >= 3.0`)
//   - If `IsAxeItem(attackerHeldItem)`, disables the shield for 100 ticks via `DisableShieldWithAxe`
//   - Otherwise broadcasts `EntityEventShieldBlock` (29) and `minecraft:item.shield.block`
func (s *Server) TryBlockDamageWithShield(
	session *PlayerSession,
	rawDamage float32,
	sourceX, sourceZ float64,
	hasSourcePos bool,
	attackerHeldItem string,
	isProjectile bool,
	piercingLevel int,
) (blocked bool, shieldDisabled bool) {
	if s == nil || session == nil || !session.IsBlockingWithShield() {
		return false, false
	}
	if s.IsPlayerShieldDisabled(session) || session.IsItemOnCooldown(ShieldItemID) {
		return false, false
	}
	if piercingLevel > 0 {
		return false, false
	}
	snap := session.Snapshot()
	if hasSourcePos && !CanShieldBlockFrom(snap.X, snap.Z, snap.Yaw, sourceX, sourceZ) {
		return false, false
	}

	s.DamageActiveShield(session, rawDamage)

	if IsAxeWeapon(attackerHeldItem) {
		s.DisableShieldWithAxe(session, ShieldAxeDisableTicks)
		return true, true
	}

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(snap.EntityID, EntityEventShieldBlock))
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.shield.block", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
	if isProjectile {
		s.TriggerDeflectedProjectile(session)
	}
	return true, false
}

// DeflectArrowFromSource attempts to deflect an incoming arrow/projectile with
// `session`'s raised shield, checking block angle and `piercingLevel == 0`,
// reversing the projectile entity's velocity on deflection, applying shield
// durability wear, and firing `TriggerDeflectedProjectile`.
func (s *Server) DeflectArrowFromSource(
	session *PlayerSession,
	arrowEntityID int32,
	rawDamage float32,
	sourceX, sourceZ float64,
	hasSourcePos bool,
	piercingLevel int,
) bool {
	blocked, _ := s.TryBlockDamageWithShield(session, rawDamage, sourceX, sourceZ, hasSourcePos, "", true, piercingLevel)
	if !blocked {
		return false
	}
	if arrowEntityID > 0 && s.entities != nil {
		s.entities.Update(arrowEntityID, func(e *world.Entity) {
			e.VelocityX = -e.VelocityX / 5
			e.VelocityY = -e.VelocityY / 5
			e.VelocityZ = -e.VelocityZ / 5
			e.Yaw += 180.0
		})
	}
	return true
}

// DamagePlayerWithArmorBypassShield applies `DamagePlayerWithArmor` while
// bypassing shield projectile deflection (used when a `minecraft:piercing`
// arrow pierces through a raised shield or after a directional shield check
// determined the hit came from behind).
func (s *Server) DamagePlayerWithArmorBypassShield(session *PlayerSession, rawDamage float32, cause string) float32 {
	if s == nil || session == nil || rawDamage <= 0 || session.IsDead() {
		return 0
	}
	wasBlocking := session.IsBlockingWithShield()
	if wasBlocking {
		session.SetBlockingWithShield(false)
		defer session.SetBlockingWithShield(true)
	}
	return s.DamagePlayerWithArmor(session, rawDamage, cause)
}

// ---------------------------------------------------------------------------
// 5. Unified Server Tick for Ranged Weapons, Tridents, and Arrow Pickups
// ---------------------------------------------------------------------------

// TickRangedWeaponsAndProjectiles steps active ranged weapon draw timers,
// Riptide spin-attack dashes, Loyalty returning tridents, and grounded
// arrow/trident pickups for all connected players.
func (s *Server) TickRangedWeaponsAndProjectiles() {
	if s == nil {
		return
	}
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		p.TickItemCooldowns()
		s.TickRangedWeaponDraw(p)
		if ds := s.playerDrawState(p); ds != nil {
			ds.mu.Lock()
			ripTicks := ds.riptideTicks
			ripImp := ds.riptideImpaling
			if ripTicks > 0 {
				ds.riptideTicks--
			}
			ds.mu.Unlock()
			if ripTicks > 0 {
				snap := p.Snapshot()
				lx, ly, lz := ElytraLookVector(snap.Yaw, snap.Pitch)
				s.executeRiptideSpinSweep(p, snap.X, snap.Y, snap.Z, lx, ly, lz, ripImp)
			}
		}
		s.TryPickupGroundedProjectiles(p)
	}
	s.TickThrownTridents()
}
