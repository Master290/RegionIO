// Player death and respawn lifecycle, fall/fire/campfire/powder-snow damage,
// armor/weapon enchantments, melee combat, and entity interaction handlers.
package server

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// IsDead reports whether session is currently dead and awaiting respawn.
func (session *PlayerSession) IsDead() bool {
	if session == nil {
		return false
	}
	session.mu.RLock()
	hp := session.health
	session.mu.RUnlock()
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	if hp > 0 {
		st.dead = false
		return false
	}
	return true
}

// SetLastDeathLocation records the player's most recent death GlobalPos.
func (session *PlayerSession) SetLastDeathLocation(dim string, x, y, z int32) {
	if session == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	st := getSurvivalState(session)
	st.mu.Lock()
	st.hasLastDeathLocation = true
	st.lastDeathDim = normDim
	st.lastDeathPos = [3]int32{x, y, z}
	st.mu.Unlock()
}

// LastDeathLocation returns the player's most recent death GlobalPos, if recorded.
func (session *PlayerSession) LastDeathLocation() (dim string, pos [3]int32, ok bool) {
	if session == nil {
		return "", [3]int32{}, false
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.lastDeathDim, st.lastDeathPos, st.hasLastDeathLocation
}

// ClearLastDeathLocation clears the player's recorded last death location.
func (session *PlayerSession) ClearLastDeathLocation() {
	if session == nil {
		return
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	st.hasLastDeathLocation = false
	st.lastDeathDim = ""
	st.lastDeathPos = [3]int32{}
	st.mu.Unlock()
}

// DeathTicks returns the elapsed ticks since death for a dead player session.
func (session *PlayerSession) DeathTicks() int {
	if session == nil {
		return 0
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.deathTicks
}

// SetDeathState restores dead/death-tick state from persistent playerdata.
func (session *PlayerSession) SetDeathState(dead bool, deathTicks int) {
	if session == nil {
		return
	}
	if deathTicks < 0 {
		deathTicks = 0
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	st.dead = dead
	if dead {
		st.deathTicks = deathTicks
		st.removedAfterDeath = deathTicks >= 20
	} else {
		st.deathTicks = 0
		st.removedAfterDeath = false
	}
	st.mu.Unlock()
}

// RemovedAfterDeath reports whether a dead player has completed their 20-tick
// death animation and should no longer be visible to nearby entity trackers.
func (session *PlayerSession) RemovedAfterDeath() bool {
	if session == nil {
		return false
	}
	if session.Health() > 0 {
		st := getSurvivalState(session)
		st.mu.Lock()
		st.dead = false
		st.deathTicks = 0
		st.removedAfterDeath = false
		st.mu.Unlock()
		return false
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.dead && st.removedAfterDeath
}

// RespawnSeq returns a monotonically increasing counter bumped on each respawn
// so entity trackers know to remove and re-add the player entity for viewers.
func (session *PlayerSession) RespawnSeq() uint32 {
	if session == nil {
		return 0
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.respawnSeq
}

// SetPlayerEntitySyncFunc registers a callback invoked to immediately flush
// entity visibility updates when nearby players die or respawn.
func (s *Server) SetPlayerEntitySyncFunc(session *PlayerSession, fn func()) {
	if session == nil {
		return
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	st.entitySyncFn = fn
	st.mu.Unlock()
}

func hasEntitySyncHandler(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	ok := st.entitySyncFn != nil
	st.mu.Unlock()
	return ok
}

// NotifyNearbyEntityTrackers immediately invokes registered entity visibility
// sync callbacks for joined players in dim whose view covers chunk (cx, cz).
func (s *Server) NotifyNearbyEntityTrackers(dim string, cx, cz int32) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	s.playersMu.RLock()
	players := make([]*PlayerSession, 0, len(s.players))
	for _, player := range s.players {
		if player != nil && player.IsJoined() {
			players = append(players, player)
		}
	}
	s.playersMu.RUnlock()

	var fns []func()
	for _, player := range players {
		if player.Dimension() != normDim {
			continue
		}
		snap := player.Snapshot()
		pcx := int32(int64(math.Floor(snap.X)) >> 4)
		pcz := int32(int64(math.Floor(snap.Z)) >> 4)
		if chunkDistance(pcx, pcz, cx, cz) <= int32(snap.ViewDistance) {
			st := getSurvivalState(player)
			st.mu.Lock()
			fn := st.entitySyncFn
			st.mu.Unlock()
			if fn != nil {
				fns = append(fns, fn)
			}
		}
	}
	for _, fn := range fns {
		fn()
	}
}

// EncodePlayerDeathEntityDataPacket encodes a clientbound set_entity_data packet
// setting DATA_POSE = PoseDying (7) and DATA_HEALTH_ID = 0.0 for a dying player.
func EncodePlayerDeathEntityDataPacket(entityID int32) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(entityID)
	w.Byte(EntityDataPoseID)
	w.VarInt(EntityDataSerializerPose)
	w.VarInt(int32(PoseDying))
	w.Byte(EntityDataLivingHealthID)
	w.VarInt(EntityDataSerializerFloat)
	w.Float32(0.0)
	w.Byte(0xFF)
	return w.Bytes()
}

// TickAllPlayerDeaths advances vanilla 20-tick death timers on dead players,
// broadcasting death poof particles (EntityEventPoof=60) and updating trackers.
func (s *Server) TickAllPlayerDeaths() {
	if s == nil {
		return
	}
	s.playersMu.RLock()
	players := make([]*PlayerSession, 0, len(s.players))
	for _, p := range s.players {
		if p != nil && p.IsJoined() {
			players = append(players, p)
		}
	}
	s.playersMu.RUnlock()

	for _, p := range players {
		if !p.IsDead() {
			continue
		}
		st := getSurvivalState(p)
		st.mu.Lock()
		st.deathTicks++
		reachedPoof := st.deathTicks == 20 && !st.removedAfterDeath
		if reachedPoof {
			st.removedAfterDeath = true
		}
		st.mu.Unlock()

		if reachedPoof {
			snap := p.Snapshot()
			dim := world.NormalizeDimension(snap.Dimension)
			cx := int32(int64(math.Floor(snap.X)) >> 4)
			cz := int32(int64(math.Floor(snap.Z)) >> 4)
			s.BroadcastDimensionChunkExcept(dim, cx, cz, p.Profile.UUID, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(snap.EntityID, EntityEventPoof))
			s.NotifyNearbyEntityTrackers(dim, cx, cz)
		}
	}
}

// FallDistance returns the distance accumulated during the player's current fall.
func (session *PlayerSession) FallDistance() float64 {
	if session == nil {
		return 0
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.fallDistance
}

// ResetFallDistance resets the player's accumulated fall distance to 0.
func (session *PlayerSession) ResetFallDistance() {
	if session == nil {
		return
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	st.fallDistance = 0
	st.mu.Unlock()
}

// SetFallDistance sets the player's accumulated fall distance.
func (session *PlayerSession) SetFallDistance(dist float64) {
	if session == nil {
		return
	}
	if dist < 0 {
		dist = 0
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	st.fallDistance = dist
	st.mu.Unlock()
}

// ResetPlayerFallDistance resets session's accumulated fall distance to 0.
func (s *Server) ResetPlayerFallDistance(session *PlayerSession) {
	if session != nil {
		session.ResetFallDistance()
	}
}

// ArmorEnchantmentProtection returns the fraction of damage (in [0, 0.80]) absorbed
// by enchantments on the player's equipped armor pieces (slots 5..8) for cause.
func (session *PlayerSession) ArmorEnchantmentProtection(cause string) float32 {
	if session == nil {
		return 0
	}
	var armorMetas []ItemMeta
	for slot := ArmorSlotHead; slot <= ArmorSlotFeet; slot++ {
		if !session.InventorySlot(slot).IsEmpty() {
			armorMetas = append(armorMetas, GetSlotItemMeta(session, slot))
		}
	}
	if len(armorMetas) == 0 {
		return 0
	}
	return EnchantmentArmorProtection(armorMetas, cause)
}

// PlayerWeaponAttackBonus returns the extra melee damage granted by enchantments
// (Sharpness, Smite, Bane of Arthropods) on session's held weapon against targetEntityType.
func (s *Server) PlayerWeaponAttackBonus(session *PlayerSession, targetEntityType string) float32 {
	if session == nil {
		return 0
	}
	return EnchantmentAttackBonus(session.HeldItemMeta(), targetEntityType)
}

// DamageHeldItem applies durability wear to session's currently held item when in
// survival mode (respecting Unbreaking and removing the item if it breaks).
func (s *Server) DamageHeldItem(session *PlayerSession, amount int32) bool {
	if s == nil || session == nil || amount <= 0 {
		return false
	}
	if session.Snapshot().GameMode != GameModeSurvival {
		return false
	}
	slot := session.HeldInventorySlot()
	if slot < 0 {
		return false
	}
	heldID := session.InventorySlot(slot).ResolvedID()
	broke := s.DamagePlayerItem(session, slot, amount)
	if broke && heldID != "" {
		s.RecordItemBroken(session, heldID)
	}
	return broke
}

// AttackEntityWithEnchantments performs a melee attack against targetEntityID,
// applying weapon enchantment bonus damage (Sharpness/Smite/Bane of Arthropods),
// wearing the held weapon's durability in survival mode, and spawning XP orbs on kill.
func (s *Server) AttackEntityWithEnchantments(session *PlayerSession, targetEntityID int32) (dealtDamage float32, killed bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0, false
	}
	if session.Snapshot().GameMode == GameModeSpectator {
		s.SetSpectatorCamera(session, targetEntityID)
		return 0, false
	}
	if victim := s.playerByEntityID(targetEntityID); victim != nil {
		if !s.PvP() {
			return 0, false
		}
		dealt, killed := s.AttackEntity(session, targetEntityID)
		if dealt > 0 {
			s.SetEntityAttacker(targetEntityID, session.EntityID)
			s.RecordPlayerDamageDealt(session, dealt)
			s.DamageHeldItem(session, 1)
		}
		if killed {
			s.RecordEntityKilled(session, "minecraft:player")
			s.RecordKilledByEntity(victim, "minecraft:player")
		}
		return dealt, killed
	}
	target := s.entities.Get(targetEntityID)
	if target == nil || target.IsItem() {
		return 0, false
	}
	if IsVehicleEntity(target.TypeName) {
		scale := session.CurrentAttackStrengthScale(0.5)
		weaponDmg := BasePlayerAttackDamage
		if ws, ok := vanillaWeapons[canonicalItemName(session.HeldItem().ResolvedID())]; ok {
			weaponDmg = ws.AttackDamage
		}
		baseDmg := weaponDmg * (0.2 + scale*scale*0.8)
		session.ResetAttackCooldown()
		if baseDmg < 1.0 {
			baseDmg = 1.0
		}
		destroyed := s.DamageVehicle(target.ID, baseDmg, session)
		return baseDmg, destroyed
	}
	scale := session.CurrentAttackStrengthScale(0.5)
	bonus := s.PlayerWeaponAttackBonus(session, target.TypeName) * scale
	frameSt, hadFrame := s.ItemFrameState(targetEntityID)

	dealt, killed := s.AttackEntity(session, targetEntityID)
	if hadFrame {
		if _, stillThere := s.ItemFrameState(targetEntityID); stillThere {
			s.RefreshItemFrameComparators(targetEntityID)
		} else {
			s.refreshRemovedItemFrameComparators(frameSt)
		}
	}
	if dealt <= 0 {
		return 0, false
	}
	s.SetEntityAttacker(targetEntityID, session.EntityID)
	s.DamageHeldItem(session, 1)

	if bonus > 0 {
		dealt += bonus
		chunkPos := target.ChunkPos()
		s.BroadcastDimensionChunk(target.EffectiveDimension(), chunkPos.X, chunkPos.Z, PlayAnimateCB,
			EncodeAnimatePacket(target.ID, AnimateMagicCriticalHit))
		if !killed {
			rem := s.MobHealth(targetEntityID) - bonus
			if rem > 0 {
				s.SetMobHealth(targetEntityID, rem)
			} else {
				killed = true
				s.SetMobHealth(targetEntityID, 0)
				s.OnEntityDiedWithEffects(target.ID)
				deathSnd, deathSrc := mobDeathSound(target.TypeName)
				s.BroadcastDimensionChunk(target.EffectiveDimension(), chunkPos.X, chunkPos.Z, PlaySoundPacketID,
					EncodeSoundPacket(deathSnd, deathSrc, target.X, target.Y, target.Z, 1.0, 1.0, 0))
				s.BroadcastDimensionChunk(target.EffectiveDimension(), chunkPos.X, chunkPos.Z, protocol.PlayEntityEvent,
					EncodeEntityEventPacket(target.ID, EntityEventDeath))
				raiderHandled := s.OnRaiderKilled(target.ID, session)
				s.entities.Remove(target.ID)
				s.BroadcastDimensionChunk(target.EffectiveDimension(), chunkPos.X, chunkPos.Z, protocol.PlayRemoveEntities,
					encodeRemoveEntitiesPacket(nil, []int32{target.ID}))
				if !raiderHandled && s.DoMobLoot() {
					for _, drop := range MobLootDrops(target.TypeName, nil) {
						s.SpawnItemEntityInDimension(target.EffectiveDimension(), target.X, target.Y+0.25, target.Z, drop)
					}
				}
			}
		}
	}
	s.RecordPlayerDamageDealt(session, dealt)
	if killed {
		s.RecordEntityKilled(session, target.TypeName)
		s.TriggerEntityKilled(session, target.TypeName)
		if s.DoMobLoot() {
			if xp := mobKillXPPoints(target.TypeName); xp > 0 {
				s.SpawnExperienceOrbsInDimension(target.EffectiveDimension(), target.X, target.Y+0.25, target.Z, xp)
			}
		}
	}
	return dealt, killed
}

func mobKillXPPoints(typeName string) int32 {
	switch normalizeFoodItemID(typeName) {
	case MobTypeZombie, "minecraft:skeleton", "minecraft:spider", "minecraft:creeper", "minecraft:enderman":
		return 5
	case MobTypePig, "minecraft:cow", "minecraft:sheep", "minecraft:chicken":
		return 2
	default:
		return 0
	}
}

// HandlePlayerAttackPacket decodes a 26.1.2 serverbound attack (0x01) packet and
// executes an enchantment-aware melee attack against the target entity (or
// attaches the spectator camera in Spectator mode).
func (s *Server) HandlePlayerAttackPacket(session *PlayerSession, r *protocol.Reader) error {
	entityID, err := r.VarInt()
	if err != nil {
		return err
	}
	if s != nil && session != nil {
		if session.Snapshot().GameMode == GameModeSpectator {
			s.SetSpectatorCamera(session, entityID)
			return nil
		}
		s.AttackEntityWithEnchantments(session, entityID)
	}
	return nil
}

// HandlePlayerInteractPacket decodes a serverbound interact (0x1a) packet and
// executes an enchantment-aware melee attack when Action == InteractActionAttack,
// or right-click entity interaction (e.g. opening villager trading UI) otherwise.
func (s *Server) HandlePlayerInteractPacket(session *PlayerSession, r *protocol.Reader) error {
	pkt, err := DecodeInteractPacket(r)
	if err != nil {
		return err
	}
	if pkt.Action == InteractActionInteractAt {
		if math.IsNaN(float64(pkt.TargetX)) || math.IsNaN(float64(pkt.TargetY)) || math.IsNaN(float64(pkt.TargetZ)) ||
			math.IsInf(float64(pkt.TargetX), 0) || math.IsInf(float64(pkt.TargetY), 0) || math.IsInf(float64(pkt.TargetZ), 0) {
			return fmt.Errorf("interact: invalid target coordinates")
		}
	}
	if pkt.Action != InteractActionAttack && pkt.Hand != HandMain && pkt.Hand != HandOffHand {
		return fmt.Errorf("interact: invalid hand %d", pkt.Hand)
	}
	if s != nil && session != nil {
		isSpectator := session.Snapshot().GameMode == GameModeSpectator
		if !isSpectator && !s.CanInteractWithEntity(session, pkt.EntityID) {
			return nil
		}
		switch pkt.Action {
		case InteractActionAttack:
			if isSpectator {
				s.SetSpectatorCamera(session, pkt.EntityID)
				return nil
			}
			s.AttackEntityWithEnchantments(session, pkt.EntityID)
		case InteractActionInteractAt:
			if isSpectator {
				return nil
			}
			if s.InteractWithDecorationAt(session, pkt.EntityID, pkt.Hand, float64(pkt.TargetX), float64(pkt.TargetY), float64(pkt.TargetZ), true) {
				s.RefreshItemFrameComparators(pkt.EntityID)
				return nil
			}
			if handled, _, err := s.InteractWithVehicle(session, pkt.EntityID); handled || err != nil {
				return err
			}
			if handled, err := s.interactWithEquineEntityHand(session, pkt.EntityID, pkt.UsingSecondaryAction || session.IsSneaking(), pkt.Hand); handled || err != nil {
				return err
			}
		default:
			if isSpectator {
				return nil
			}
			if s.InteractWithZombieVillager(session, pkt.EntityID, nil) {
				return nil
			}
			if handled, _, err := s.InteractWithVehicle(session, pkt.EntityID); handled || err != nil {
				return err
			}
			sneaking := pkt.UsingSecondaryAction || session.IsSneaking()
			if handled, err := s.interactWithEquineEntityHand(session, pkt.EntityID, sneaking, pkt.Hand); handled || err != nil {
				return err
			}
			if s.entities != nil {
				if ent := s.entities.Get(pkt.EntityID); ent != nil && IsDecorationEntity(ent.TypeName) {
					if s.InteractWithDecoration(session, pkt.EntityID, pkt.Hand) {
						s.RefreshItemFrameComparators(pkt.EntityID)
						return nil
					}
				}
			}
			_, isVil := s.VillagerState(pkt.EntityID)
			if sneaking && isVil && s.tryFeedVillagerWithHand(session, pkt.EntityID, pkt.Hand) {
				return nil
			}
			opened, _, _ := s.InteractWithEntity(session, pkt.EntityID)
			if opened {
				snap := session.Snapshot()
				s.FaceVillagerTowardPlayer(pkt.EntityID, snap.X, snap.Z)
				s.RecordTalkedToVillager(session)
			} else if isVil {
				s.tryFeedVillagerWithHand(session, pkt.EntityID, pkt.Hand)
			}
			s.RefreshItemFrameComparators(pkt.EntityID)
		}
	}
	return nil
}

// TryFeedVillager attempts to give 1 held villager food item (bread, carrot,
// potato, beetroot) from session's main hand to a non-sleeping villager entity,
// advancing its FoodLevel via AddVillagerFood and consuming 1 item in Survival.
func (s *Server) TryFeedVillager(session *PlayerSession, entityID int32) bool {
	return s.tryFeedVillagerWithHand(session, entityID, HandMain)
}

func (s *Server) tryFeedVillagerWithHand(session *PlayerSession, entityID int32, hand int32) bool {
	if s == nil || session == nil || session.IsDead() || s.IsVillagerSleeping(entityID) {
		return false
	}
	if _, ok := s.VillagerState(entityID); !ok {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return false
	}
	itemID := canonicalItemName(stack.ResolvedID())
	if VillagerFoodValue(itemID) <= 0 {
		return false
	}
	s.AddVillagerFood(entityID, itemID, 1)
	if session.Snapshot().GameMode != GameModeCreative {
		stack.Count--
		if stack.Count <= 0 {
			stack = world.ItemStack{}
		}
		_ = session.SetInventorySlot(slot, stack)
		if session.send != nil {
			_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, session.NextContainerStateID(), slot, stack))
		}
		s.TriggerInventoryChanged(session)
	}
	return true
}

// InteractWithEquineEntity handles right-clicking an equine or llama entity:
//   - If sneaking with an empty hand on a tamed mob, opens ClientboundHorseScreenOpenPacket.
//   - If sneaking or holding equipment/food/chest/shears, delegates to InteractWithTameableMob.
//   - Otherwise (not sneaking, adult, unridden), mounts the player onto the equine/llama.
func (s *Server) InteractWithEquineEntity(session *PlayerSession, entityID int32, sneaking bool) (bool, error) {
	return s.interactWithEquineEntityHand(session, entityID, sneaking, HandMain)
}

func (s *Server) interactWithEquineEntityHand(session *PlayerSession, entityID int32, sneaking bool, hand int32) (bool, error) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsHorseLikeMob(ent.TypeName) {
		return false, nil
	}
	_, held := session.handSlotAndStack(hand)
	if sneaking && held.IsEmpty() && s.IsMobTamed(entityID) {
		cid, err := s.OpenEquineInventory(session, entityID)
		return cid > 0 || err != nil, err
	}
	if sneaking || !held.IsEmpty() {
		if handled, _ := s.InteractWithTameableMob(session, entityID, nil); handled {
			return true, nil
		}
		if sneaking {
			return false, nil
		}
	}
	if !s.IsMobBaby(entityID) && s.EquineRider(entityID) == 0 {
		if !s.IsMobTamed(entityID) {
			_, _ = s.InteractWithTameableMob(session, entityID, nil)
		}
		if s.MountEquine(session.EntityID, entityID) {
			return true, nil
		}
	}
	return false, nil
}

// StrikeLightningInThunderstorm spawns a lightning bolt at (dim, x, y, z) and,
// when the server weather is thundering, rolls TrySpawnSkeletonTrapOnLightning.
func (s *Server) StrikeLightningInThunderstorm(dim string, x, y, z float64, rng *rand.Rand) (boltID, trapHorseID int32, trapSpawned bool) {
	if s == nil {
		return 0, 0, false
	}
	boltID, sx, sy, sz, _ := s.SpawnLightningBolt(dim, x, y, z, rng)
	if s.IsThundering() {
		trapHorseID, trapSpawned = s.TrySpawnSkeletonTrapOnLightning(dim, sx, sy, sz, false, rng)
	}
	return boltID, trapHorseID, trapSpawned
}

// DamagePlayer applies amount damage to session in survival or adventure mode,
// sends hurt_animation and set_health, and handles player death when health
// drops to 0 or below. Returns true if the damage killed the player.
func (s *Server) DamagePlayer(session *PlayerSession, amount float32, cause string) bool {
	if s == nil || session == nil || amount <= 0 || session.IsDead() {
		return false
	}

	switch cause {
	case "fall", "stalagmite", "ender_pearl":
		if !s.FallDamage() {
			return false
		}
	case "fire", "in_fire", "on_fire", "lava", "hot_floor", "fireball":
		if !s.FireDamage() {
			return false
		}
	case "drown", "drowning":
		if !s.DrowningDamage() {
			return false
		}
	case "freeze", "freezing":
		if !s.FreezeDamage() {
			return false
		}
	case "player":
		if !s.PvP() {
			return false
		}
	}

	isKillCommand := cause == "kill" || cause == "generic_kill"
	isOutOfWorld := cause == "out_of_world" || cause == "void"
	isOutOfBorder := cause == "out_of_border" || cause == "outside_border" || cause == "world_border"

	// Check game mode & alive state before mutating invulnerability frames.
	session.mu.RLock()
	gm := session.gameMode
	curHP := session.health
	session.mu.RUnlock()
	if curHP <= 0 {
		return false
	}
	if !isKillCommand {
		if gm == GameModeSpectator || (gm == GameModeCreative && !isOutOfWorld) {
			return false
		}
	}

	// Enforce vanilla 20-tick invulnerability window (10-tick half-period immunity,
	// with stronger-hit delta upgrade) for all non-bypassing damage causes.
	if !isKillCommand && !isOutOfWorld && !isOutOfBorder {
		cs := getCombatState(session)
		hs := getHungerState(session)
		cs.mu.Lock()
		hs.mu.Lock()
		alreadyEvaluated := cs.invulnerableTicks > InvulnerableHalfPeriodTicks &&
			(cs.invulnerableTicks > hs.lastSeenCombatInvuln || cs.lastHurtDamage != hs.lastSeenCombatHurt)
		if alreadyEvaluated {
			hs.lastSeenCombatInvuln = cs.invulnerableTicks
			hs.lastSeenCombatHurt = cs.lastHurtDamage
			hs.lastDamageCause = cause
			hs.mu.Unlock()
			cs.mu.Unlock()
		} else if cs.invulnerableTicks > InvulnerableHalfPeriodTicks &&
			hs.lastDamageCause == "indirect_magic" && cause == "mob" {
			// Guardian laser fires indirect_magic followed on the same tick by its
			// pre-subtracted mobAttack residual; allow the paired residual once and
			// keep the active 10-tick i-frame window for all subsequent hits.
			cs.lastHurtDamage += amount
			hs.lastSeenCombatInvuln = cs.invulnerableTicks
			hs.lastSeenCombatHurt = cs.lastHurtDamage
			hs.lastDamageCause = cause
			hs.mu.Unlock()
			cs.mu.Unlock()
		} else {
			effAmt, nextTicks, nextLastHurt, allowed := EvaluateInvulnerabilityDamage(amount, cause, cs.invulnerableTicks, cs.lastHurtDamage)
			if !allowed {
				hs.mu.Unlock()
				cs.mu.Unlock()
				return false
			}
			cs.invulnerableTicks = nextTicks
			cs.lastHurtDamage = nextLastHurt
			hs.lastSeenCombatInvuln = nextTicks
			hs.lastSeenCombatHurt = nextLastHurt
			hs.lastDamageCause = cause
			hs.mu.Unlock()
			cs.mu.Unlock()
			amount = effAmt
		}
	}

	if !isOutOfBorder && !isKillCommand && !isOutOfWorld {
		if prot := session.ArmorEnchantmentProtection(cause); prot > 0 {
			amount *= 1.0 - prot
			if amount <= 0 {
				return false
			}
		}
	}

	dim := session.Dimension()
	session.mu.Lock()
	if !isKillCommand && (session.gameMode == GameModeSpectator || (session.gameMode == GameModeCreative && !isOutOfWorld)) {
		session.mu.Unlock()
		return false
	}
	if session.health <= 0 {
		session.mu.Unlock()
		return false
	}
	newHealth := session.health - amount
	died := false
	if isKillCommand || newHealth <= 0 {
		newHealth = 0
		died = true
	}
	session.health = newHealth
	food := session.foodLevel
	saturation := session.foodSaturation
	entityID := session.EntityID
	name := session.Profile.Name
	pos := session.position
	send := session.send
	session.mu.Unlock()

	s.RecordPlayerDamageTaken(session, amount)
	s.DismountShoulderParrots(session)
	s.OnPlayerDamagedWithEffects(session, false)

	if cause != "starve" && cause != "void" && cause != "out_of_world" && !isOutOfBorder {
		for slot := ArmorSlotHead; slot <= ArmorSlotFeet; slot++ {
			st := session.InventorySlot(slot)
			if !st.IsEmpty() {
				if s.DamagePlayerItem(session, slot, 1) {
					s.RecordItemBroken(session, st.ResolvedID())
				}
			}
		}
	}

	if s.IsPlayerSleeping(session) {
		s.WakePlayerFromBed(session)
	}

	if died && s.TryConsumeTotemOfUndying(session, cause) {
		died = false
		newHealth = 1.0
	}

	cx := int32(int64(math.Floor(pos[0])) >> 4)
	cz := int32(int64(math.Floor(pos[2])) >> 4)
	hurtPayload := EncodeHurtAnimation(entityID, 0)
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayHurtAnimation, hurtPayload)

	if send != nil {
		_ = send(protocol.PlaySetHealth, EncodeSetHealth(newHealth, food, saturation))
	}
	s.SyncHealthObjectives(session)

	if died {
		s.StopUsingSpyglass(session)
		s.RecordPlayerDeath(session)
		s.OnPlayerDiedWithEffects(session)
		s.DespawnPlayerFishingBobber(session)
		s.DismountPlayerVehicle(session)
		_ = s.CloseContainer(session, 0, true)

		bx := int32(math.Floor(pos[0]))
		by := int32(math.Floor(pos[1]))
		bz := int32(math.Floor(pos[2]))
		st := getSurvivalState(session)
		st.mu.Lock()
		st.dead = true
		st.deathTicks = 0
		st.removedAfterDeath = false
		st.fallDistance = 0
		st.hasLastDeathLocation = true
		st.lastDeathDim = world.NormalizeDimension(dim)
		st.lastDeathPos = [3]int32{bx, by, bz}
		st.mu.Unlock()

		if name == "" {
			name = "Player"
		}
		var deathMsg string
		switch cause {
		case "fall":
			deathMsg = fmt.Sprintf("%s fell from a high place", name)
		case "bad_respawn_point":
			deathMsg = fmt.Sprintf("%s was killed by [Intentional Game Design]", name)
		case "out_of_border", "outside_border", "world_border":
			deathMsg = fmt.Sprintf("%s left the confines of this world", name)
		default:
			if comp := s.FormatDeathMessage(session, cause, ""); comp.PlainText() != "" {
				deathMsg = comp.PlainText()
			} else {
				deathMsg = fmt.Sprintf("%s died", name)
			}
		}
		killPacketMsg := deathMsg
		if !s.ShowDeathMessages() {
			killPacketMsg = ""
		}
		if send != nil && !s.DoImmediateRespawn() {
			_ = send(protocol.PlayPlayerCombatKill, EncodePlayerCombatKill(entityID, killPacketMsg))
		}
		if !isCombatDeathCause(cause) {
			s.IncrementCriteriaObjectives(session.Profile.Name, "deathCount", 1)
			if s.ShowDeathMessages() {
				if cause == "bad_respawn_point" || isOutOfBorder {
					chatW := protocol.NewWriter(len(deathMsg) + 8)
					chatW.Raw(nbt.Marshal(nbt.String(deathMsg)))
					chatW.Bool(false)
					s.Broadcast(protocol.PlaySystemChat, chatW.Bytes())
				} else {
					s.BroadcastDeathMessage(session, cause, "")
				}
			}
		}
		if !s.KeepInventory() {
			s.DropPlayerDeathInventoryAndXP(session)
		}
		s.BroadcastDimensionChunkExcept(dim, cx, cz, session.Profile.UUID, protocol.PlayEntityEvent,
			EncodeEntityEventPacket(entityID, EntityEventDeath))
		s.BroadcastDimensionChunkExcept(dim, cx, cz, session.Profile.UUID, protocol.PlaySetEntityData,
			EncodePlayerDeathEntityDataPacket(entityID))
		if s.IsHardcore() {
			session.mu.Lock()
			session.gameMode = GameModeSpectator
			session.mu.Unlock()
			s.BroadcastPlayerGameModeUpdate(session)
		}
		if s.DoImmediateRespawn() && !s.IsHardcore() {
			_ = s.RespawnPlayer(session)
		}
	}
	return died
}

func isCombatDeathCause(cause string) bool {
	switch cause {
	case "player", "mob", "zombie", "skeleton", "spider", "enderman", "creeper", "arrow", "projectile":
		return true
	default:
		return false
	}
}

// HandlePlayerFall updates session's accumulated fall distance from vertical
// movement (oldY -> newY) and applies fall damage (ceil(fallDistance - 3.0))
// upon landing on the ground. Returns the damage applied (0 if none).
func (s *Server) HandlePlayerFall(session *PlayerSession, oldY, newY float64, wasOnGround, onGround bool) float32 {
	if s == nil || session == nil || session.IsDead() {
		return 0
	}
	snap := session.Snapshot()
	st := getSurvivalState(session)

	if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || snap.Flying || session.IsFlying() || s.PlayerMountedVehicle(session) != 0 {
		st.mu.Lock()
		st.fallDistance = 0
		st.mu.Unlock()
		return 0
	}

	if cache := s.DimensionChunks(world.NormalizeDimension(snap.Dimension)); cache != nil {
		bx, by, bz := int(math.Floor(snap.X)), int(math.Floor(newY)), int(math.Floor(snap.Z))
		minY, maxY := cache.MinY(), cache.MaxY()
		var blkFeet, blkHead uint16
		if by >= minY && by < maxY {
			blkFeet = cache.GetBlock(bx, by, bz)
		}
		if by+1 >= minY && by+1 < maxY {
			blkHead = cache.GetBlock(bx, by+1, bz)
		}
		if isFallResetBlockState(blkFeet) || isFallResetBlockState(blkHead) {
			st.mu.Lock()
			st.fallDistance = 0
			st.mu.Unlock()
			return 0
		}
		if !onGround && (IsLavaFluidBlock2612(blkFeet) || IsLavaFluidBlock2612(blkHead)) {
			st.mu.Lock()
			st.fallDistance *= 0.5
			st.mu.Unlock()
		}
	}

	dy := newY - oldY
	jumped := false
	fellFar := false
	st.mu.Lock()
	if dy < 0 {
		st.fallDistance += -dy
		if st.fallDistance > 0.5 {
			fellFar = true
		}
	} else if !onGround && wasOnGround {
		// Jumping upward from ground starts a fresh airborne trajectory.
		st.fallDistance = 0
		if dy > 0 {
			jumped = true
		}
	}
	if !onGround {
		st.mu.Unlock()
		if jumped || fellFar {
			s.DismountShoulderParrots(session)
		}
		return 0
	}
	totalFall := st.fallDistance
	st.fallDistance = 0
	st.mu.Unlock()

	if totalFall > 0.5 {
		s.DismountShoulderParrots(session)
		if trampled, res := s.CheckPlayerFarmlandTrample(session, totalFall, nil); trampled && len(res.Changes) > 0 {
			dim := world.NormalizeDimension(snap.Dimension)
			s.broadcastDimensionBlockChanges(dim, s.DimensionChunks(dim), res.Changes, res.LightChanged)
		}
	}

	if !s.FallDamage() || session.HasSlowFalling() {
		return 0
	}
	blockMult := float32(1.0)
	if cache := s.DimensionChunks(world.NormalizeDimension(snap.Dimension)); cache != nil {
		bx := int(math.Floor(snap.X))
		bz := int(math.Floor(snap.Z))
		minY, maxY := cache.MinY(), cache.MaxY()
		safeFall := FallDamageThreshold + float64(session.JumpBoostLevel())
		candYs := [2]int{int(math.Floor(newY - 0.2)), int(math.Floor(newY))}
		for _, candY := range candYs {
			if stalagDmg, onStalagmite := cache.StalagmiteFallDamageWithSafeFall(bx, candY, bz, totalFall, safeFall); onStalagmite {
				if stalagDmg <= 0 {
					return 0
				}
				prot := session.ArmorEnchantmentProtection("stalagmite")
				resMult := session.ResistanceDamageMultiplier("stalagmite")
				s.DamagePlayerWithEffects(session, stalagDmg, "stalagmite")
				return stalagDmg * resMult * (1.0 - prot)
			}
		}
		sneaking := session.IsSneaking()
		for _, candY := range [2]int{int(math.Floor(newY)), int(math.Floor(newY - 0.2))} {
			if candY < minY || candY >= maxY {
				continue
			}
			if m, matched := fallDamageBlockMultiplier(cache.GetBlock(bx, candY, bz), sneaking); matched {
				blockMult = m
				break
			}
		}
	}
	if blockMult <= 0 {
		return 0
	}
	if totalFall <= FallDamageThreshold {
		return 0
	}
	rawDamage := float32(math.Ceil(totalFall - FallDamageThreshold))
	jb := session.JumpBoostLevel()
	effectiveBase := rawDamage
	if jb > 0 {
		effectiveBase -= float32(jb)
	}
	if effectiveBase <= 0 {
		return 0
	}
	scaledBase := effectiveBase * blockMult
	if scaledBase <= 0 {
		return 0
	}
	prot := session.ArmorEnchantmentProtection("fall")
	resMult := session.ResistanceDamageMultiplier("fall")
	passAmount := scaledBase
	if jb > 0 {
		passAmount += float32(jb)
	}
	s.DamagePlayerWithEffects(session, passAmount, "fall")
	return scaledBase * resMult * (1.0 - prot)
}

// RespawnPlayer restores a dead (or respawning) player's health and hunger to
// full, sends the clientbound respawn packet, teleports the player to their
// spawn point (or world default spawn), and re-synchronizes abilities, health,
// held slot, and inventory.
func (s *Server) RespawnPlayer(session *PlayerSession) error {
	if s == nil || session == nil {
		return errors.New("server: nil player session")
	}
	if !session.IsDead() {
		if s.CompleteEndCreditsExit(session) {
			prevDim := session.Dimension()
			s.clearHiddenForEndCredits(session)
			toDim, destX, destY, destZ, yaw, pitch, invalidHome := s.resolveEndReturnSpawnWithCheck(session)
			if invalidHome && session.send != nil {
				ev := protocol.NewWriter(5)
				ev.Byte(protocol.GameEventNoRespawnBlockAvailable)
				ev.Float32(0)
				_ = session.send(protocol.PlayGameEvent, ev.Bytes())
			}
			if err := s.ChangePlayerDimension(session, toDim, destX, destY, destZ, yaw, pitch); err != nil {
				return err
			}
			if world.NormalizeDimension(prevDim) != world.NormalizeDimension(toDim) {
				s.TriggerChangeDimension(session, toDim)
			}
			return nil
		}
		if session.Dimension() == world.DimensionEnd {
			_, err := s.TravelThroughEndPortal(session)
			return err
		}
	}

	prevSnap := session.Snapshot()
	prevDim := world.NormalizeDimension(prevSnap.Dimension)
	prevCX := int32(int64(math.Floor(prevSnap.X)) >> 4)
	prevCZ := int32(int64(math.Floor(prevSnap.Z)) >> 4)

	st := getSurvivalState(session)
	st.mu.Lock()
	st.dead = false
	st.deathTicks = 0
	st.removedAfterDeath = false
	st.fallDistance = 0
	st.ticksFrozen = 0
	st.freezeTickCounter = 0
	st.respawnSeq++
	st.mu.Unlock()

	cs := getCombatState(session)
	hs := getHungerState(session)
	cs.mu.Lock()
	cs.invulnerableTicks = 0
	cs.lastHurtDamage = 0
	hs.mu.Lock()
	hs.lastSeenCombatInvuln = 0
	hs.lastSeenCombatHurt = 0
	hs.invulnTickedMask = 0
	hs.lastDamageCause = ""
	hs.voidDamageTick = 0
	hs.respirationTick = 0
	hs.lastSyncedAir = 300
	hs.airSyncedInit = false
	hs.lastSyncedOnFire = false
	hs.lastSyncedSwimming = false
	hs.hasLastEnvPos = false
	hs.mu.Unlock()
	cs.mu.Unlock()

	session.SetAirSupply(300)
	session.SetSwimming(false)
	s.SetPlayerFireTicks(session, 0)
	session.SetFoodExhaustion(0)
	session.SetFoodTickTimer(0)
	session.SetBlockingWithShield(false)
	s.StopUsingSpyglass(session)
	s.StopPlayerFallFlying(session)
	s.DismountPlayerVehicle(session)
	s.CancelEating(session)
	s.DespawnPlayerFishingBobber(session)
	s.WakePlayerFromBed(session)
	s.ClearPlayerEffects(session)

	isHC := s.IsHardcore()
	session.mu.Lock()
	session.health = world.DefaultPlayerHealth
	session.foodLevel = world.DefaultPlayerFoodLevel
	session.foodSaturation = world.DefaultPlayerSaturation
	if isHC {
		session.gameMode = GameModeSpectator
	}
	mode := session.gameMode
	selectedSlot := session.selectedSlot
	send := session.send
	session.mu.Unlock()

	if isHC {
		s.BroadcastPlayerGameModeUpdate(session)
	}

	targetDim, targetX, targetY, targetZ, targetYaw, targetPitch, _, invalidHome := s.ResolvePlayerRespawn(session)
	session.SetDimension(targetDim)
	targetCache := s.DimensionChunks(targetDim)
	targetCX := int32(int64(math.Floor(targetX)) >> 4)
	targetCZ := int32(int64(math.Floor(targetZ)) >> 4)

	if send != nil {
		if invalidHome {
			ev := protocol.NewWriter(5)
			ev.Byte(protocol.GameEventNoRespawnBlockAvailable)
			ev.Float32(0)
			if err := send(protocol.PlayGameEvent, ev.Bytes()); err != nil {
				return err
			}
		}
		if err := send(protocol.PlayRespawn, s.EncodeSessionRespawnPacket(session, targetDim, mode, protocol.RespawnKeepNothing)); err != nil {
			return err
		}
		if prevDim != targetDim {
			ev := protocol.NewWriter(5)
			ev.Byte(protocol.GameEventStartWaitingChunks)
			ev.Float32(0)
			if err := send(protocol.PlayGameEvent, ev.Bytes()); err != nil {
				return err
			}
			if switchFn := getPlayerDimSwitchFunc(session); switchFn != nil && targetCache != nil {
				switchFn(targetCache, targetCX, targetCZ)
			}
		}
	} else if prevDim != targetDim {
		if switchFn := getPlayerDimSwitchFunc(session); switchFn != nil && targetCache != nil {
			switchFn(targetCache, targetCX, targetCZ)
		}
	}

	if err := s.TeleportPlayer(session, targetX, targetY, targetZ, targetYaw, targetPitch); err != nil {
		return err
	}

	if send != nil {
		defDim := world.DimensionOverworld
		wx, wy, wz, wyaw := s.WorldSpawn()
		defX, defY, defZ, defYaw, defPitch := wx, wy, wz, wyaw, float32(0)
		if snap := session.Snapshot(); snap.HasSpawn {
			defDim = world.NormalizeDimension(snap.SpawnDimension)
			defX, defY, defZ = int(snap.SpawnX), int(snap.SpawnY), int(snap.SpawnZ)
			defYaw, defPitch = snap.SpawnYaw, snap.SpawnPitch
		}
		_ = send(protocol.PlayDefaultSpawnPos, EncodeDefaultSpawnPosPacket(defDim, defX, defY, defZ, defYaw, defPitch))
		s.SendDifficultyToPlayer(session)
		_ = s.SendPlayerExperience(session)
		_ = s.SendPlayerActiveEffects(session)
		s.SendWorldBorderToPlayer(session)
		_ = send(protocol.PlaySetTime, s.SetTimePacket())

		var abilityFlags byte
		switch mode {
		case GameModeCreative:
			abilityFlags = 0x0F
		case GameModeSpectator:
			abilityFlags = 0x07
		default:
			abilityFlags = 0x00
		}
		ab := protocol.NewWriter(9)
		ab.Byte(abilityFlags)
		ab.Float32(0.05)
		ab.Float32(0.1)
		_ = send(protocol.PlayAbilities, ab.Bytes())

		heldW := protocol.NewWriter(4)
		heldW.VarInt(selectedSlot)
		_ = send(protocol.PlaySetHeldSlot, heldW.Bytes())

		_ = send(protocol.PlaySetEntityData, s.PlayerAvatarEntityDataPacketByEntityID(session.EntityID))
		_ = s.SendPlayerAttributes(session)
		_ = s.syncPlayerInventoryContainer(session)
		_ = send(protocol.PlaySetHealth, EncodeSetHealth(world.DefaultPlayerHealth, world.DefaultPlayerFoodLevel, world.DefaultPlayerSaturation))
	}

	if prevDim != targetDim {
		s.BroadcastDimensionChunkExcept(prevDim, prevCX, prevCZ, session.Profile.UUID, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{session.EntityID}))
		s.NotifyNearbyEntityTrackers(prevDim, prevCX, prevCZ)
	} else if prevCX != targetCX || prevCZ != targetCZ {
		s.NotifyNearbyEntityTrackers(prevDim, prevCX, prevCZ)
	}
	s.NotifyNearbyEntityTrackers(targetDim, targetCX, targetCZ)
	return nil
}

// TickAllPlayersCampfireContactDamage applies lit campfire contact damage and
// powder snow freezing ticks to all connected players.
func (s *Server) TickAllPlayersCampfireContactDamage() {
	if s == nil {
		return
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()
	for _, sess := range sessions {
		s.ApplyCampfireContactDamageToPlayer(sess)
		s.StepPlayerPowderSnow(sess)
		s.StepPlayerFluidAndBubbleColumn(sess)
	}
}

// FireContactDamage records fire contact damage applied to a player standing in fire or soul_fire.
type FireContactDamage struct {
	Player       *PlayerSession
	Damage       float32
	SetFireTicks int
}

// CheckPlayersInFire checks all connected players for contact with fire (1.0 damage,
// 160 fire ticks) or soul_fire (2.0 damage, 160 fire ticks) and applies contact damage.
func (s *Server) CheckPlayersInFire() []FireContactDamage {
	if s == nil {
		return nil
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	var out []FireContactDamage
	for _, sess := range sessions {
		if sess == nil || sess.IsDead() {
			continue
		}
		snap := sess.Snapshot()
		if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || snap.Health <= 0 {
			continue
		}
		dim := world.NormalizeDimension(snap.Dimension)
		cache := s.DimensionChunks(dim)
		if cache == nil {
			continue
		}
		bx, by, bz := int(math.Floor(snap.X)), int(math.Floor(snap.Y)), int(math.Floor(snap.Z))
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			continue
		}
		st := cache.GetBlock(bx, by, bz)
		if !world.IsFireBlock(st) {
			continue
		}
		rawDmg := world.FireDamageForBlock(st)
		s.ApplyPlayerFireBlockContactDamage(sess)
		if s.PlayerFireTicks(sess) < 160 {
			s.SetPlayerFireTicks(sess, 160)
		}
		out = append(out, FireContactDamage{
			Player:       sess,
			Damage:       rawDmg,
			SetFireTicks: 160,
		})
	}
	return out
}

// TickFire synchronizes fire/TNT/fluid gamerules to dimension caches and processes
// player fire contact damage on each server tick.
func (s *Server) TickFire() {
	if s == nil {
		return
	}
	s.syncTNTAndFireRulesToCaches()
	s.syncFluidConversionRulesToCaches()
	_ = s.CheckPlayersInFire()
}

// CanPlayerWalkOnPowderSnow reports whether session is wearing leather_boots
// and can walk on top of powder_snow without sinking.
func (s *Server) CanPlayerWalkOnPowderSnow(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	return world.CanEntityWalkOnPowderSnow(session.InventorySlot(ArmorSlotFeet).ResolvedID())
}

// PlayerTicksFrozen returns session's current powder_snow freeze ticks (0..140).
func (s *Server) PlayerTicksFrozen(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.ticksFrozen
}

// SetPlayerTicksFrozen sets session's powder_snow freeze ticks (clamped to 0..140).
func (s *Server) SetPlayerTicksFrozen(session *PlayerSession, ticks int) {
	if session == nil {
		return
	}
	if ticks < 0 {
		ticks = 0
	} else if ticks > world.PowderSnowMinFreezeTicks {
		ticks = world.PowderSnowMinFreezeTicks
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	st.ticksFrozen = ticks
	st.mu.Unlock()
}

// StepPlayerPowderSnow advances session's powder_snow freezing counter by 1 tick
// (or cools down by 2 ticks outside powder_snow / with leather armor), melts
// powder_snow when the player is burning, and deals 1.0 freeze damage every 40 ticks when fully frozen.
func (s *Server) StepPlayerPowderSnow(session *PlayerSession) (ticksFrozen int, fullyFrozen bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return 0, false
	}
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return 0, false
	}
	bx, by, bz := int(math.Floor(snap.X)), int(math.Floor(snap.Y)), int(math.Floor(snap.Z))
	inPowderSnow := false
	if by >= world.MinY && by < world.MinY+world.WorldHeight {
		inPowderSnow = world.IsPowderSnowBlock(cache.GetBlock(bx, by, bz))
		if !inPowderSnow && by+1 < world.MinY+world.WorldHeight {
			inPowderSnow = world.IsPowderSnowBlock(cache.GetBlock(bx, by+1, bz))
		}
	}
	if inPowderSnow && s.PlayerFireTicks(session) > 0 {
		if melted, upd := cache.ExtinguishBurningEntityInPowderSnowAt(bx, by, bz, true, true); melted {
			s.SetPlayerFireTicks(session, 0)
			s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
			inPowderSnow = false
		}
	}

	bootsID := session.InventorySlot(ArmorSlotFeet).ResolvedID()
	_ = world.CanEntityWalkOnPowderSnow(bootsID)
	hasLeatherArmor := world.IsEntityFreezeImmuneByArmor(
		session.InventorySlot(ArmorSlotHead).ResolvedID(),
		session.InventorySlot(ArmorSlotHead+1).ResolvedID(),
		session.InventorySlot(ArmorSlotHead+2).ResolvedID(),
		bootsID,
	)

	st := getSurvivalState(session)
	st.mu.Lock()
	nextFrozen, frozen := world.StepPowderSnowFreezing(inPowderSnow, hasLeatherArmor, st.ticksFrozen)
	st.ticksFrozen = nextFrozen
	shouldDamage := false
	if frozen && snap.GameMode != GameModeCreative {
		st.freezeTickCounter++
		if st.freezeTickCounter >= world.PowderSnowFreezeDamageIntervalTicks {
			st.freezeTickCounter = 0
			shouldDamage = true
		}
	} else {
		st.freezeTickCounter = 0
	}
	st.mu.Unlock()

	if shouldDamage {
		s.DamagePlayer(session, world.PowderSnowFreezeDamage, "freeze")
	}
	return nextFrozen, frozen
}

func isFallResetBlockState(st uint16) bool {
	if st == world.StateAir {
		return false
	}
	if isWaterOrBubbleOrWaterloggedState(st) {
		return true
	}
	switch world.BlockName(st) {
	case "minecraft:cobweb",
		"minecraft:powder_snow",
		"minecraft:vine",
		"minecraft:ladder",
		"minecraft:scaffolding",
		"minecraft:sweet_berry_bush",
		"minecraft:weeping_vines",
		"minecraft:weeping_vines_plant",
		"minecraft:twisting_vines",
		"minecraft:twisting_vines_plant",
		"minecraft:cave_vines",
		"minecraft:cave_vines_plant":
		return true
	}
	return false
}

func fallDamageBlockMultiplier(st uint16, sneaking bool) (float32, bool) {
	if st == world.StateAir {
		return 1.0, false
	}
	if isFallResetBlockState(st) {
		return 0.0, true
	}
	if IsLavaFluidBlock2612(st) {
		return 0.5, true
	}
	name := world.BlockName(st)
	switch name {
	case "minecraft:slime_block":
		if !sneaking {
			return 0.0, true
		}
		return 1.0, false
	case "minecraft:hay_block", "minecraft:honey_block":
		return 0.2, true
	}
	if strings.HasSuffix(name, "_bed") {
		return 0.5, true
	}
	return 1.0, false
}

func isSuffocatingBlock(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	if world.LightOpacity(state) < 15 {
		return false
	}
	name, props, ok := world.BlockStateProperties(state)
	if !ok || name == "" {
		return false
	}
	switch name {
	case "minecraft:glass", "minecraft:tinted_glass", "minecraft:ice", "minecraft:frosted_ice",
		"minecraft:slime_block", "minecraft:honey_block", "minecraft:tnt", "minecraft:barrier",
		"minecraft:spawner", "minecraft:trial_spawner", "minecraft:beacon", "minecraft:mangrove_roots",
		"minecraft:shulker_box", "minecraft:moving_piston", "minecraft:piston_head":
		return false
	case "minecraft:piston", "minecraft:sticky_piston":
		if props["extended"] == "true" {
			return false
		}
	}
	if strings.HasSuffix(name, "_stained_glass") ||
		strings.HasSuffix(name, "_leaves") ||
		strings.HasSuffix(name, "_copper_grate") ||
		strings.HasSuffix(name, "_shulker_box") {
		return false
	}
	boxes := world.BlockCollisionBoxes(state)
	if len(boxes) != 1 {
		return false
	}
	b := boxes[0]
	return b.MinX <= 0 && b.MinY <= 0 && b.MinZ <= 0 && b.MaxX >= 1 && b.MaxY >= 1 && b.MaxZ >= 1
}

func hasFrostWalkerBoots(session *PlayerSession) bool {
	if session == nil || session.InventorySlot(ArmorSlotFeet).IsEmpty() {
		return false
	}
	return GetSlotItemMeta(session, ArmorSlotFeet).EnchantmentLevel(EnchantFrostWalker) > 0
}

func isPlayerTouchingCactus(cache *world.Cache, minY, maxY int, px, py, pz, height float64) bool {
	if cache == nil {
		return false
	}
	const halfW = 0.31
	minBX := int(math.Floor(px - halfW))
	maxBX := int(math.Floor(px + halfW))
	minBY := int(math.Floor(py - 0.05))
	maxBY := int(math.Floor(py + height))
	minBZ := int(math.Floor(pz - halfW))
	maxBZ := int(math.Floor(pz + halfW))
	if minBY < minY {
		minBY = minY
	}
	if maxBY >= maxY {
		maxBY = maxY - 1
	}
	for by := minBY; by <= maxBY; by++ {
		for bx := minBX; bx <= maxBX; bx++ {
			for bz := minBZ; bz <= maxBZ; bz++ {
				blk := cache.GetBlock(bx, by, bz)
				if blk != world.StateAir && world.BlockName(blk) == "minecraft:cactus" {
					return true
				}
			}
		}
	}
	return false
}

func isPricklySweetBerryBush(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	name, props, ok := world.BlockStateProperties(state)
	if !ok || name != "minecraft:sweet_berry_bush" {
		return false
	}
	age := props["age"]
	return age != "" && age != "0"
}

func (s *Server) computePlayerEntityFlagsAndPose(session *PlayerSession) (flags byte, pose byte) {
	if session == nil {
		return 0, PoseStanding
	}
	flags = ComputePlayerSharedFlags(session)
	if s != nil && s.PlayerFireTicks(session) > 0 {
		flags |= EntitySharedFlagOnFire
	}
	swimming := session.IsSwimming()
	if swimming {
		flags |= EntitySharedFlagSwimming
	}
	pose = ComputePlayerPose(session)
	if s != nil && s.IsPlayerSleeping(session) {
		pose = PoseSleeping
	} else if swimming && !session.IsFallFlying() {
		pose = PoseSwimming
	}
	return flags, pose
}

func (s *Server) syncPlayerEntityFlagsAndPose(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	snap := session.Snapshot()
	flags, pose := s.computePlayerEntityFlagsAndPose(session)
	pkt := EncodePlayerSharedFlagsAndPoseDataPacket(snap.EntityID, flags, pose)
	if session.send != nil {
		_ = session.send(protocol.PlaySetEntityData, pkt)
	}
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunkExcept(snap.Dimension, cx, cz, session.Profile.UUID, protocol.PlaySetEntityData, pkt)
}

const (
	invulnTickBitHunger   uint8 = 1 << 0
	invulnTickBitEnv      uint8 = 1 << 1
	invulnTickBitEntities uint8 = 1 << 2
)

// advancePlayerInvulnTick decrements session's hurt invulnerability counter by 1
// tick at most once per server tick across hunger, environment, and entity loops.
func advancePlayerInvulnTick(session *PlayerSession, phaseBit uint8) {
	if session == nil {
		return
	}
	hs := peekHungerState(session)
	if hs == nil {
		return
	}
	cs := getCombatState(session)
	cs.mu.Lock()
	hs.mu.Lock()
	shouldDecrement := hs.invulnTickedMask == 0 || (hs.invulnTickedMask&phaseBit) != 0
	if shouldDecrement {
		if cs.invulnerableTicks > 0 {
			cs.invulnerableTicks--
			if cs.invulnerableTicks <= 0 {
				cs.invulnerableTicks = 0
				cs.lastHurtDamage = 0
			}
		}
		hs.invulnTickedMask = phaseBit
	} else {
		hs.invulnTickedMask |= phaseBit
	}
	hs.lastSeenCombatInvuln = cs.invulnerableTicks
	hs.lastSeenCombatHurt = cs.lastHurtDamage
	if cs.invulnerableTicks <= InvulnerableHalfPeriodTicks {
		hs.lastDamageCause = ""
	}
	hs.mu.Unlock()
	cs.mu.Unlock()
}

func (s *Server) tickAllPlayersInvulnForEntities() {
	if s == nil {
		return
	}
	bufPtr := playerSessionSlicePool.Get().(*[]*PlayerSession)
	players := (*bufPtr)[:0]
	s.playersMu.RLock()
	for _, p := range s.players {
		if p != nil {
			players = append(players, p)
		}
	}
	s.playersMu.RUnlock()
	for _, p := range players {
		advancePlayerInvulnTick(p, invulnTickBitEntities)
	}
	clear(players)
	*bufPtr = players[:0]
	playerSessionSlicePool.Put(bufPtr)
}

// TickAllPlayersEnvironment runs one 20-TPS server tick of environmental survival
// hazards for all connected players: invulnerability countdown (when not already
// advanced by TickAllPlayersHunger), void damage, fluid/bubble-column/swimming
// state, drowning with Respiration & DATA_AIR_SUPPLY_ID sync, lava, fire/campfire/
// powder-snow contact, burning over time with EntitySharedFlagOnFire sync,
// suffocation, magma block, cactus, sweet berry bush, wither rose, and death timers.
func (s *Server) TickAllPlayersEnvironment() {
	if s == nil {
		return
	}
	bufPtr := playerSessionSlicePool.Get().(*[]*PlayerSession)
	players := (*bufPtr)[:0]
	s.playersMu.RLock()
	for _, p := range s.players {
		if p != nil {
			players = append(players, p)
		}
	}
	s.playersMu.RUnlock()

	for _, sess := range players {
		if sess == nil || sess.IsDead() {
			continue
		}
		hs := getHungerState(sess)

		// Advance hurt invulnerability timer once per tick if not already decremented
		// on this tick by TickAllPlayersHunger or TickEntities.
		advancePlayerInvulnTick(sess, invulnTickBitEnv)

		snap := sess.Snapshot()
		if snap.Health <= 0 {
			continue
		}
		dim := world.NormalizeDimension(snap.Dimension)
		cache := s.DimensionChunks(dim)
		dimMinY := world.MinY
		dimMaxY := world.MinY + world.WorldHeight
		if cache != nil {
			dimMinY = cache.MinY()
			dimMaxY = cache.MaxY()
		} else if dim == world.DimensionNether || dim == world.DimensionEnd {
			dimMinY = 0
			dimMaxY = 256
		}

		// 1. Void damage (out_of_world): Y < dimMinY - 64.0 -> 4.0 HP every 10 ticks,
		// bypassing armor, invulnerability frames, and Creative (only Spectator is exempt).
		if snap.Y < float64(dimMinY)-64.0 && snap.GameMode != GameModeSpectator {
			hs.mu.Lock()
			shouldVoidHit := hs.voidDamageTick <= 0
			if shouldVoidHit {
				hs.voidDamageTick = 9
			} else {
				hs.voidDamageTick--
			}
			hs.mu.Unlock()
			if shouldVoidHit {
				s.DamagePlayer(sess, 4.0, "out_of_world")
				if sess.IsDead() {
					continue
				}
			}
		} else {
			hs.mu.Lock()
			hs.voidDamageTick = 0
			hs.mu.Unlock()
		}

		if snap.GameMode == GameModeSpectator {
			if sess.IsSwimming() {
				sess.SetSwimming(false)
				s.syncPlayerEntityFlagsAndPose(sess)
			}
			if s.PlayerFireTicks(sess) > 0 {
				s.SetPlayerFireTicks(sess, 0)
			}
			continue
		}

		// 2. Fluid, bubble column, and swimming pose/flags state.
		_, _, _, inBubble, inWater := s.StepPlayerFluidAndBubbleColumn(sess)

		eyeHeight := 1.62
		if sess.IsSwimming() || sess.IsFallFlying() {
			eyeHeight = 0.4
		} else if sess.IsSneaking() {
			eyeHeight = 1.27
		}
		bx := int(math.Floor(snap.X))
		by := int(math.Floor(snap.Y))
		bz := int(math.Floor(snap.Z))
		eyeBY := int(math.Floor(snap.Y + eyeHeight))

		getBlk := func(x, y, z int) uint16 {
			if cache == nil || y < dimMinY || y >= dimMaxY {
				return world.StateAir
			}
			return cache.GetBlock(x, y, z)
		}
		feetState := getBlk(bx, by, bz)
		headState := getBlk(bx, by+1, bz)
		eyeState := getBlk(bx, eyeBY, bz)

		// 3. Drowning: decrement AirSupply (respecting Respiration) when eyes are in water
		// (outside bubble columns and without Water Breathing / Conduit Power / Creative).
		eyesInBubble := world.IsBubbleColumnBlock(eyeState)
		eyesInWater := !eyesInBubble && isWaterOrBubbleOrWaterloggedState(eyeState)
		air := sess.AirSupply()
		if eyesInWater {
			if snap.GameMode != GameModeCreative && !sess.HasWaterBreathing() && !sess.HasPlayerEffect(EffectConduitPower) {
				respLvl := 0
				if !sess.InventorySlot(ArmorSlotHead).IsEmpty() {
					respLvl = GetSlotItemMeta(sess, ArmorSlotHead).EnchantmentLevel(EnchantRespiration)
				}
				shouldDec := true
				if respLvl > 0 {
					hs.mu.Lock()
					hs.respirationTick++
					shouldDec = hs.respirationTick%(respLvl+1) == 0
					hs.mu.Unlock()
				}
				if shouldDec {
					air--
					if air <= -20 {
						air = 0
						sess.SetAirSupply(air)
						s.DamagePlayerWithEffects(sess, 2.0, "drown")
					} else {
						sess.SetAirSupply(air)
					}
				}
			}
		} else {
			if air < 300 {
				air += 4
				if air > 300 {
					air = 300
				}
				sess.SetAirSupply(air)
			}
			hs.mu.Lock()
			hs.respirationTick = 0
			hs.mu.Unlock()
		}
		hs.mu.Lock()
		syncAir := (!hs.airSyncedInit && air != 300) || (hs.airSyncedInit && hs.lastSyncedAir != air)
		if syncAir {
			hs.airSyncedInit = true
			hs.lastSyncedAir = air
		}
		hs.mu.Unlock()
		if syncAir {
			s.SyncPlayerAirSupply(sess, air)
		}
		if sess.IsDead() {
			continue
		}

		// 4. Lava contact: 4.0 HP lava damage, 300 fire ticks (15s), halve fall distance.
		inLava := IsLavaFluidBlock2612(feetState) || IsLavaFluidBlock2612(headState)
		if inLava {
			if fd := sess.FallDistance(); fd > 0 {
				sess.SetFallDistance(fd * 0.5)
			}
			if snap.GameMode != GameModeCreative {
				if s.PlayerFireTicks(sess) < 300 {
					s.SetPlayerFireTicks(sess, 300)
				}
				s.DamagePlayerWithArmor(sess, 4.0, "lava")
				if sess.IsDead() {
					continue
				}
			}
		}

		// 5. Fire block contact, lit campfire contact, and powder snow freezing.
		inFireBlock := world.IsFireBlock(feetState) || world.IsFireBlock(headState)
		if inFireBlock && snap.GameMode != GameModeCreative {
			s.ApplyPlayerFireBlockContactDamage(sess)
			if s.PlayerFireTicks(sess) < 160 {
				s.SetPlayerFireTicks(sess, 160)
			}
			if sess.IsDead() {
				continue
			}
		}
		s.ApplyCampfireContactDamageToPlayer(sess)
		if sess.IsDead() {
			continue
		}
		s.StepPlayerPowderSnow(sess)
		if sess.IsDead() {
			continue
		}

		// 6. Burning over time (on_fire): extinguish in water/rain (unless in lava/fire),
		// decrement fire ticks, deal 1.0 HP every 20 ticks, and sync EntitySharedFlagOnFire.
		ft := s.PlayerFireTicks(sess)
		if ft > 0 {
			inRain := s.IsRaining() && dim == world.DimensionOverworld && s.CanSeeSkyInDim(dim, bx, by, bz)
			if !inLava && !inFireBlock && (inWater || inBubble || inRain) {
				s.SetPlayerFireTicks(sess, 0)
				ft = 0
			} else {
				shouldBurnDmg := (ft%20 == 0) && !inLava && snap.GameMode != GameModeCreative && !sess.HasFireResistance()
				ft--
				s.SetPlayerFireTicks(sess, ft)
				if shouldBurnDmg {
					s.DamagePlayerWithEffects(sess, 1.0, "on_fire")
				}
			}
		}
		isOnFire := s.PlayerFireTicks(sess) > 0
		hs.mu.Lock()
		fireTransition := hs.lastSyncedOnFire != isOnFire
		if fireTransition {
			hs.lastSyncedOnFire = isOnFire
		}
		hs.mu.Unlock()
		if fireTransition {
			s.syncPlayerEntityFlagsAndPose(sess)
		}
		if sess.IsDead() {
			continue
		}

		// 7. Suffocation (in_wall): head inside a full opaque solid suffocating block.
		if snap.GameMode != GameModeCreative && isSuffocatingBlock(eyeState) {
			s.DamagePlayerWithEffects(sess, 1.0, "in_wall")
			if sess.IsDead() {
				continue
			}
		}

		// 8. Magma block (hot_floor): standing on magma_block while not sneaking,
		// not Fire Resistance, and not wearing Frost Walker boots.
		if snap.GameMode != GameModeCreative && snap.OnGround && !sess.IsSneaking() && !sess.HasFireResistance() && !hasFrostWalkerBoots(sess) {
			belowY := int(math.Floor(snap.Y - 0.05))
			if world.BlockName(getBlk(bx, belowY, bz)) == "minecraft:magma_block" {
				s.DamagePlayerWithArmor(sess, 1.0, "hot_floor")
				if sess.IsDead() {
					continue
				}
			}
		}

		// 9. Cactus contact damage.
		if snap.GameMode != GameModeCreative && cache != nil {
			bodyHeight := 1.8
			if sess.IsSwimming() || sess.IsFallFlying() {
				bodyHeight = 0.6
			} else if sess.IsSneaking() {
				bodyHeight = 1.5
			}
			if isPlayerTouchingCactus(cache, dimMinY, dimMaxY, snap.X, snap.Y, snap.Z, bodyHeight) {
				s.DamagePlayerWithArmor(sess, 1.0, "cactus")
				if sess.IsDead() {
					continue
				}
			}
		}

		// 10. Sweet Berry Bush: moving inside sweet_berry_bush with age >= 1.
		hs.mu.Lock()
		movedInBush := hs.hasLastEnvPos && (math.Abs(snap.X-hs.lastEnvX) >= 0.003 ||
			math.Abs(snap.Y-hs.lastEnvY) >= 0.003 ||
			math.Abs(snap.Z-hs.lastEnvZ) >= 0.003)
		hs.hasLastEnvPos = true
		hs.lastEnvX = snap.X
		hs.lastEnvY = snap.Y
		hs.lastEnvZ = snap.Z
		hs.mu.Unlock()
		if snap.GameMode != GameModeCreative && movedInBush && (isPricklySweetBerryBush(feetState) || isPricklySweetBerryBush(headState)) {
			s.DamagePlayerWithArmor(sess, 1.0, "sweet_berry_bush")
			if sess.IsDead() {
				continue
			}
		}

		// 11. Wither Rose: touching wither_rose applies Wither I for 40 ticks (2s).
		if snap.GameMode != GameModeCreative && s.Difficulty() != DifficultyPeaceful &&
			(world.BlockName(feetState) == "minecraft:wither_rose" || world.BlockName(headState) == "minecraft:wither_rose") {
			if cur, ok := sess.PlayerEffect(EffectWither); !ok || (cur.Amplifier == 0 && cur.Duration < 40) {
				s.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectWither, 40, 0))
			}
		}
	}

	clear(players)
	*bufPtr = players[:0]
	playerSessionSlicePool.Put(bufPtr)

	s.TickAllPlayerDeaths()
}
