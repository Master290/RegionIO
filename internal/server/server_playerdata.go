// Player data persistence and NBT serialization/deserialization for player
// sessions (playerdata/<uuid>.dat, experience, advancements, recipe book,
// active effects, and per-slot item metadata).
package server

import (
	"os"
	"path/filepath"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// SavePlayerData persists a single player session's data to <world>/playerdata/<uuid>.dat,
// advancements to <world>/advancements/<uuid>.json, and statistics to <world>/stats/<uuid>.json.
func (s *Server) SavePlayerData(session *PlayerSession) error {
	if session == nil {
		return nil
	}
	advErr := s.SavePlayerAdvancementsFile(session)
	statsErr := s.SavePlayerStatsFile(session)
	if s.store != nil {
		if err := s.store.SavePlayerData(session.Profile.UUID, session.PlayerData()); err != nil {
			return err
		}
	} else if s.cfg.WorldDir != "" {
		playerDir := filepath.Join(s.cfg.WorldDir, "playerdata")
		if err := os.MkdirAll(playerDir, 0o755); err != nil {
			return err
		}
		encoded, err := world.MarshalPlayerDataNBT(session.PlayerData())
		if err != nil {
			return err
		}
		target := filepath.Join(playerDir, world.FormatPlayerUUID(session.Profile.UUID)+".dat")
		if err := writeFileAtomic(target, encoded, 0o644); err != nil {
			return err
		}
	}
	if advErr != nil {
		return advErr
	}
	return statsErr
}

// SaveAllPlayers persists all currently connected players' data to disk.
func (s *Server) SaveAllPlayers() error {
	if s.store == nil && s.cfg.WorldDir == "" {
		return nil
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, p := range s.players {
		sessions = append(sessions, p)
	}
	s.playersMu.RUnlock()

	var firstErr error
	for _, p := range sessions {
		if err := s.SavePlayerData(p); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ApplyPlayerData populates the session's gameplay and inventory state from d.
func (session *PlayerSession) ApplyPlayerData(d world.PlayerData) {
	if session == nil {
		return
	}
	session.SetDimension(d.Dimension)
	session.SetFoodExhaustion(d.FoodExhaustion)
	session.SetFoodTickTimer(d.FoodTickTimer)
	if pst := getPlayerPortalState(session); pst != nil {
		pst.mu.Lock()
		if d.PortalCooldown > 0 {
			pst.portalCooldown = int(d.PortalCooldown)
		} else {
			pst.portalCooldown = 0
		}
		pst.seenCredits = d.SeenCredits
		pst.hasEnteredNether = d.HasEnteredNether
		pst.enteredOverworldX = d.EnteredNetherPos[0]
		pst.enteredOverworldY = d.EnteredNetherPos[1]
		pst.enteredOverworldZ = d.EnteredNetherPos[2]
		pst.mu.Unlock()
	}
	if st := getPlayerXPState(session); st != nil {
		st.mu.Lock()
		st.level = d.XpLevel
		st.totalXP = d.XpTotal
		st.progress = d.XpP
		if d.XpSeed != 0 {
			st.enchantSeed = d.XpSeed
		}
		st.mu.Unlock()
	}
	if d.Advancements != nil {
		root := nbt.NewCompound()
		root.Set("Advancements", d.Advancements)
		LoadAdvancementsFromPlayerCompound(session, root)
	}
	if d.RecipeBook != nil {
		root := nbt.NewCompound()
		root.Set("recipeBook", d.RecipeBook)
		LoadRecipeBookFromPlayerCompound(session, root)
	}
	if d.HasLastDeathLocation {
		session.SetLastDeathLocation(d.LastDeathDimension, d.LastDeathPos[0], d.LastDeathPos[1], d.LastDeathPos[2])
	} else {
		session.ClearLastDeathLocation()
	}
	session.mu.Lock()
	session.position = d.Pos
	session.yaw = d.Yaw
	session.pitch = d.Pitch
	session.onGround = d.OnGround
	if d.GameMode <= GameModeSpectator {
		session.gameMode = d.GameMode
	}
	session.hasPrevGameMode = d.HasPrevGameMode && d.PrevGameMode <= GameModeSpectator
	if session.hasPrevGameMode {
		session.prevGameMode = d.PrevGameMode
	} else {
		session.prevGameMode = 0
	}
	ab := world.DefaultPlayerAbilities(session.gameMode)
	if d.Abilities != nil {
		ab = *d.Abilities
	}
	if ab.FlySpeed <= 0 {
		ab.FlySpeed = 0.05
	}
	if ab.WalkSpeed <= 0 {
		ab.WalkSpeed = 0.1
	}
	if session.gameMode == GameModeSpectator {
		session.flying = true
	} else if session.gameMode == GameModeCreative {
		session.flying = ab.Flying
	} else {
		session.flying = false
	}
	session.flySpeed = ab.FlySpeed
	session.walkSpeed = ab.WalkSpeed
	if d.Dead {
		if d.Health < 0 {
			session.health = 0
		} else {
			session.health = d.Health
		}
	} else if d.Health > 0 {
		session.health = d.Health
	} else {
		session.health = world.DefaultPlayerHealth
	}
	session.foodLevel = d.FoodLevel
	session.foodSaturation = d.FoodSaturation
	if d.SelectedSlot >= 0 && d.SelectedSlot < world.HotbarSlotCount {
		session.selectedSlot = d.SelectedSlot
	} else {
		session.selectedSlot = 0
	}
	session.inventory = d.Inventory
	session.spawnX = d.SpawnX
	session.spawnY = d.SpawnY
	session.spawnZ = d.SpawnZ
	session.spawnYaw = d.SpawnYaw
	session.spawnPitch = d.SpawnPitch
	session.spawnForced = d.SpawnForced
	if d.SpawnDimension != "" {
		session.spawnDimension = d.SpawnDimension
	} else {
		session.spawnDimension = world.DimensionOverworld
	}
	session.hasSpawn = d.HasSpawn
	session.mu.Unlock()
	if d.Dead {
		session.SetDeathState(true, int(d.DeathTime))
	} else {
		session.SetDeathState(false, 0)
	}
	session.SetEnderChestSlots(d.EnderItems)

	effRoot := nbt.NewCompound()
	if d.ActiveEffects != nil {
		effRoot.Set("active_effects", *d.ActiveEffects)
	} else {
		effRoot.Set("active_effects", nbt.List{ElemID: nbt.TagEnd})
	}
	effRoot.Set("AbsorptionAmount", nbt.Float(d.AbsorptionAmount))
	if d.SlotPotions != nil && len(d.SlotPotions.Elems) > 0 {
		effRoot.Set("SlotPotions", *d.SlotPotions)
	}
	if d.WardenSpawnTracker != nil {
		effRoot.Set("warden_spawn_tracker", d.WardenSpawnTracker)
	}
	LoadEffectsFromPlayerCompound(session, effRoot)
	LoadPotionMetaFromPlayerCompound(session, effRoot)
	LoadSculkTrackerFromPlayerCompound(session, effRoot)
	if d.SlotMaps != nil {
		for _, elem := range d.SlotMaps.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok {
				continue
			}
			slotTag, ok1 := comp.Get("Slot")
			mapTag, ok2 := comp.Get("MapID")
			if !ok1 || !ok2 {
				continue
			}
			sb, ok1 := slotTag.(nbt.Byte)
			mi, ok2 := mapTag.(nbt.Int)
			if !ok1 || !ok2 {
				continue
			}
			slot := int(uint8(sb))
			if slot >= 0 && slot < world.PlayerInventorySlots {
				SetSlotMapID(session, slot, int32(mi))
			}
		}
	}
	if d.SlotArmorTrims != nil {
		for _, elem := range d.SlotArmorTrims.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			slotTag, ok1 := comp.Get("Slot")
			trimTag, ok2 := comp.Get("Trim")
			if !ok1 || !ok2 {
				continue
			}
			sb, ok1 := slotTag.(nbt.Byte)
			tc, ok2 := trimTag.(*nbt.Compound)
			if !ok1 || !ok2 || tc == nil {
				continue
			}
			slot := int(uint8(sb))
			if slot >= 0 && slot < world.PlayerInventorySlots {
				if trim, ok := ArmorTrimFromNBT(tc); ok {
					SetSlotArmorTrim(session, slot, trim)
				}
			}
		}
	}
	if d.SlotFireworks != nil {
		for _, elem := range d.SlotFireworks.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			slotTag, ok1 := comp.Get("Slot")
			fwTag, ok2 := comp.Get("Fireworks")
			if !ok1 || !ok2 {
				continue
			}
			sb, ok1 := slotTag.(nbt.Byte)
			fc, ok2 := fwTag.(*nbt.Compound)
			if !ok1 || !ok2 || fc == nil {
				continue
			}
			slot := int(uint8(sb))
			if slot >= 0 && slot < world.PlayerInventorySlots {
				if fw, ok := ReadFireworksNBT(fc); ok {
					SetSlotFireworks(session, slot, fw)
				}
			}
		}
	}
	if d.SlotFireworkStars != nil {
		for _, elem := range d.SlotFireworkStars.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			slotTag, ok1 := comp.Get("Slot")
			expTag, ok2 := comp.Get("Explosion")
			if !ok1 || !ok2 {
				continue
			}
			sb, ok1 := slotTag.(nbt.Byte)
			ec, ok2 := expTag.(*nbt.Compound)
			if !ok1 || !ok2 || ec == nil {
				continue
			}
			slot := int(uint8(sb))
			if slot >= 0 && slot < world.PlayerInventorySlots {
				if exp, ok := ReadFireworkExplosionNBT(ec); ok {
					SetSlotFireworkStar(session, slot, exp)
				}
			}
		}
	}
	if d.SlotLodestoneTrackers != nil {
		for _, elem := range d.SlotLodestoneTrackers.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			slotTag, ok1 := comp.Get("Slot")
			ltTag, ok2 := comp.Get("LodestoneTracker")
			if !ok1 || !ok2 {
				continue
			}
			sb, ok1 := slotTag.(nbt.Byte)
			lc, ok2 := ltTag.(*nbt.Compound)
			if !ok1 || !ok2 || lc == nil {
				continue
			}
			slot := int(uint8(sb))
			if slot >= 0 && slot < world.PlayerInventorySlots {
				if lt, ok := ReadLodestoneTrackerNBT(lc); ok {
					SetSlotLodestoneTracker(session, slot, lt)
				}
			}
		}
	}
	if d.SlotItemMetas != nil {
		for _, elem := range d.SlotItemMetas.Elems {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			slotTag, okS := comp.Get("Slot")
			if !okS {
				continue
			}
			sb, okS := slotTag.(nbt.Byte)
			if !okS {
				continue
			}
			slot := int(uint8(sb))
			if slot < 0 || slot >= world.PlayerInventorySlots {
				continue
			}
			var meta ItemMeta
			if dmgTag, ok := comp.Get("Damage"); ok {
				if dv, ok := dmgTag.(nbt.Int); ok && dv > 0 {
					meta.Damage = int32(dv)
				}
			}
			if rcTag, ok := comp.Get("RepairCost"); ok {
				if rv, ok := rcTag.(nbt.Int); ok && rv > 0 {
					meta.RepairCost = int32(rv)
				}
			}
			if cnTag, ok := comp.Get("CustomName"); ok {
				if cv, ok := cnTag.(nbt.String); ok {
					meta.CustomName = string(cv)
				}
			}
			if enchTag, ok := comp.Get("Enchantments"); ok {
				if enchComp, ok := enchTag.(*nbt.Compound); ok && enchComp != nil {
					for _, k := range enchComp.Keys() {
						if lvlTag, ok := enchComp.Get(k); ok {
							if lv, ok := lvlTag.(nbt.Int); ok && lv > 0 {
								meta.SetEnchantment(k, int(lv))
							}
						}
					}
				}
			}
			if stEnchTag, ok := comp.Get("StoredEnchantments"); ok {
				if stEnchComp, ok := stEnchTag.(*nbt.Compound); ok && stEnchComp != nil {
					for _, k := range stEnchComp.Keys() {
						if lvlTag, ok := stEnchComp.Get(k); ok {
							if lv, ok := lvlTag.(nbt.Int); ok && lv > 0 {
								meta.SetStoredEnchantment(k, int(lv))
							}
						}
					}
				}
			}
			if cpoTag, ok := comp.Get("CanPlaceOn"); ok {
				if cpoList, ok := cpoTag.(nbt.List); ok && len(cpoList.Elems) > 0 {
					for _, el := range cpoList.Elems {
						if s, ok := el.(nbt.String); ok {
							meta.CanPlaceOn = append(meta.CanPlaceOn, string(s))
						}
					}
					meta.CanPlaceOn = NormalizeAdventureBlockEntries(meta.CanPlaceOn)
				}
			}
			if cbTag, ok := comp.Get("CanBreak"); ok {
				if cbList, ok := cbTag.(nbt.List); ok && len(cbList.Elems) > 0 {
					for _, el := range cbList.Elems {
						if s, ok := el.(nbt.String); ok {
							meta.CanBreak = append(meta.CanBreak, string(s))
						}
					}
					meta.CanBreak = NormalizeAdventureBlockEntries(meta.CanBreak)
				}
			}
			if !meta.IsEmpty() {
				SetSlotItemMeta(session, slot, meta)
			}
			if wbTag, ok := comp.Get("WritableBook"); ok {
				if wbComp, ok := wbTag.(*nbt.Compound); ok && wbComp != nil {
					SetSlotWritableBook(session, slot, WritableBookContentFromNBT(wbComp))
				}
			}
			if wrbTag, ok := comp.Get("WrittenBook"); ok {
				if wrbComp, ok := wrbTag.(*nbt.Compound); ok && wrbComp != nil {
					SetSlotWrittenBook(session, slot, WrittenBookContentFromNBT(wrbComp))
				}
			}
			if dyedTag, ok := comp.Get("DyedColor"); ok {
				if dv, ok := dyedTag.(nbt.Int); ok {
					SetSlotDyedColor(session, slot, int32(dv))
				}
			}
			if instTag, ok := comp.Get("Instrument"); ok {
				if iv, ok := instTag.(nbt.String); ok && iv != "" {
					SetSlotGoatHornInstrument(session, slot, string(iv))
				}
			}
			if cpTag, ok := comp.Get("ChargedProjectiles"); ok {
				if cpList, ok := cpTag.(nbt.List); ok && len(cpList.Elems) > 0 {
					var projs []ChargedProjectile
					for _, pe := range cpList.Elems {
						pc, ok := pe.(*nbt.Compound)
						if !ok || pc == nil {
							continue
						}
						idTag, _ := pc.Get("id")
						idStr, _ := idTag.(nbt.String)
						if idStr == "" {
							continue
						}
						cnt := int32(1)
						if cTag, ok := pc.Get("count"); ok {
							if cv, ok := cTag.(nbt.Int); ok && cv > 0 {
								cnt = int32(cv)
							}
						}
						proj := ChargedProjectile{Stack: world.NewNamedItemStack(string(idStr), cnt)}
						if pTag, ok := pc.Get("potion"); ok {
							if pv, ok := pTag.(nbt.String); ok {
								proj.PotionType = string(pv)
							}
						}
						if fwTag, ok := pc.Get("fireworks"); ok {
							if fwc, ok := fwTag.(*nbt.Compound); ok && fwc != nil {
								if fw, ok := ReadFireworksNBT(fwc); ok {
									proj.Fireworks = &fw
								}
							}
						}
						projs = append(projs, proj)
					}
					if len(projs) > 0 {
						SetSlotChargedProjectiles(session, slot, projs)
					}
				}
			}
		}
	}
}

// WriteExperienceNBT writes the player's experience level, total XP, progress,
// and enchantment seed into a playerdata NBT root compound.
func (session *PlayerSession) WriteExperienceNBT(root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	lvl, total, prog := session.Experience()
	seed := session.EnchantmentSeed()
	root.Set("XpLevel", nbt.Int(lvl))
	root.Set("XpTotal", nbt.Int(total))
	root.Set("XpP", nbt.Float(prog))
	root.Set("XpSeed", nbt.Int(seed))
}

// ReadExperienceNBT restores the player's experience level, total XP, progress,
// and enchantment seed from a playerdata NBT root compound.
func (session *PlayerSession) ReadExperienceNBT(root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	st := getPlayerXPState(session)
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if t, ok := root.Get("XpLevel"); ok {
		if v, ok := t.(nbt.Int); ok && v >= 0 {
			st.level = int32(v)
		}
	}
	if t, ok := root.Get("XpTotal"); ok {
		if v, ok := t.(nbt.Int); ok && v >= 0 {
			st.totalXP = int32(v)
		}
	}
	if t, ok := root.Get("XpP"); ok {
		if v, ok := t.(nbt.Float); ok && v >= 0 {
			p := float32(v)
			if p > 1 {
				p = 1
			}
			st.progress = p
		}
	}
	if t, ok := root.Get("XpSeed"); ok {
		if v, ok := t.(nbt.Int); ok && v != 0 {
			st.enchantSeed = int32(v)
		}
	}
}

// WriteAdvancementsNBT writes the player's advancements state into a playerdata
// NBT root compound under the "Advancements" key.
func (session *PlayerSession) WriteAdvancementsNBT(root *nbt.Compound) {
	SaveAdvancementsToPlayerCompound(session, root)
}

// ReadAdvancementsNBT restores the player's advancements state from a playerdata
// NBT root compound's "Advancements" key.
func (session *PlayerSession) ReadAdvancementsNBT(root *nbt.Compound) {
	LoadAdvancementsFromPlayerCompound(session, root)
}

// WriteRecipeBookNBT writes the player's recipe book state into a playerdata
// NBT root compound under the "recipeBook" key.
func (session *PlayerSession) WriteRecipeBookNBT(root *nbt.Compound) {
	SaveRecipeBookToPlayerCompound(session, root)
}

// ReadRecipeBookNBT restores the player's recipe book state from a playerdata
// NBT root compound's "recipeBook" key.
func (session *PlayerSession) ReadRecipeBookNBT(root *nbt.Compound) {
	LoadRecipeBookFromPlayerCompound(session, root)
}

// WriteEffectsNBT writes the player's active status effects, absorption hearts,
// and slot potion metadata into a playerdata NBT root compound.
func (session *PlayerSession) WriteEffectsNBT(root *nbt.Compound) {
	SaveEffectsToPlayerCompound(session, root)
	SavePotionMetaToPlayerCompound(session, root)
}

// ReadEffectsNBT restores the player's active status effects, absorption hearts,
// and slot potion metadata from a playerdata NBT root compound.
func (session *PlayerSession) ReadEffectsNBT(root *nbt.Compound) {
	LoadEffectsFromPlayerCompound(session, root)
	LoadPotionMetaFromPlayerCompound(session, root)
}

// PlayerData exports a consistent copy of the session's state for persistence.
func (session *PlayerSession) PlayerData() world.PlayerData {
	if session == nil {
		return world.PlayerData{}
	}
	dim := session.Dimension()
	exhaustion := session.FoodExhaustion()
	tickTimer := session.FoodTickTimer()
	xpLevel, xpTotal, xpP := session.Experience()
	xpSeed := session.EnchantmentSeed()
	metaRoot := nbt.NewCompound()
	SaveAdvancementsToPlayerCompound(session, metaRoot)
	SaveRecipeBookToPlayerCompound(session, metaRoot)
	SaveEffectsToPlayerCompound(session, metaRoot)
	SavePotionMetaToPlayerCompound(session, metaRoot)
	SaveSculkTrackerToPlayerCompound(session, metaRoot)
	var advComp *nbt.Compound
	if tag, ok := metaRoot.Get("Advancements"); ok {
		advComp, _ = tag.(*nbt.Compound)
	}
	var rbComp *nbt.Compound
	if tag, ok := metaRoot.Get("recipeBook"); ok {
		rbComp, _ = tag.(*nbt.Compound)
	}
	var wstComp *nbt.Compound
	if tag, ok := metaRoot.Get("warden_spawn_tracker"); ok {
		wstComp, _ = tag.(*nbt.Compound)
	}
	var effList *nbt.List
	if tag, ok := metaRoot.Get("active_effects"); ok {
		switch v := tag.(type) {
		case nbt.List:
			cp := v
			effList = &cp
		case *nbt.List:
			effList = v
		}
	}
	var absAmount float32
	if tag, ok := metaRoot.Get("AbsorptionAmount"); ok {
		if f, ok := tag.(nbt.Float); ok {
			absAmount = float32(f)
		}
	}
	var slotPotions *nbt.List
	if tag, ok := metaRoot.Get("SlotPotions"); ok {
		switch v := tag.(type) {
		case nbt.List:
			cp := v
			slotPotions = &cp
		case *nbt.List:
			slotPotions = v
		}
	}
	var slotMaps *nbt.List
	var mapElems []nbt.Tag
	var slotArmorTrims *nbt.List
	var trimElems []nbt.Tag
	var slotFireworks *nbt.List
	var fwElems []nbt.Tag
	var slotFireworkStars *nbt.List
	var starElems []nbt.Tag
	var slotLodestoneTrackers *nbt.List
	var lodestoneElems []nbt.Tag
	var slotItemMetas *nbt.List
	var itemMetaElems []nbt.Tag
	for slot := 0; slot < world.PlayerInventorySlots; slot++ {
		st := session.InventorySlot(slot)
		if st.IsEmpty() {
			continue
		}
		if st.ResolvedID() == FilledMapItemID {
			if mapID, ok := GetSlotMapID(session, slot); ok {
				entry := nbt.NewCompound().
					Set("Slot", nbt.Byte(int8(slot))).
					Set("MapID", nbt.Int(mapID))
				mapElems = append(mapElems, entry)
			}
		}
		if trim, ok := GetSlotArmorTrim(session, slot); ok {
			if tc := ArmorTrimToNBT(trim); tc != nil {
				entry := nbt.NewCompound().
					Set("Slot", nbt.Byte(int8(slot))).
					Set("Trim", tc)
				trimElems = append(trimElems, entry)
			}
		}
		if st.ResolvedID() == FireworkRocketItemID {
			if fw, ok := GetSlotFireworks(session, slot); ok {
				if fc := WriteFireworksNBT(fw); fc != nil {
					entry := nbt.NewCompound().
						Set("Slot", nbt.Byte(int8(slot))).
						Set("Fireworks", fc)
					fwElems = append(fwElems, entry)
				}
			}
		}
		if st.ResolvedID() == FireworkStarItemID {
			if exp, ok := GetSlotFireworkStar(session, slot); ok {
				if ec := WriteFireworkExplosionNBT(exp); ec != nil {
					entry := nbt.NewCompound().
						Set("Slot", nbt.Byte(int8(slot))).
						Set("Explosion", ec)
					starElems = append(starElems, entry)
				}
			}
		}
		if IsCompassItem(st) {
			if lt, ok := GetSlotLodestoneTracker(session, slot); ok {
				if lc := WriteLodestoneTrackerNBT(lt); lc != nil {
					entry := nbt.NewCompound().
						Set("Slot", nbt.Byte(int8(slot))).
						Set("LodestoneTracker", lc)
					lodestoneElems = append(lodestoneElems, entry)
				}
			}
		}
		meta := GetSlotItemMeta(session, slot)
		wb, hasWB := GetSlotWritableBook(session, slot)
		wrb, hasWRB := GetSlotWrittenBook(session, slot)
		dyedRGB, hasDyed := GetSlotDyedColor(session, slot)
		instrument := GetSlotGoatHornInstrument(session, slot)
		chargedProjs := GetSlotChargedProjectiles(session, slot)
		if !meta.IsEmpty() || hasWB || hasWRB || hasDyed || instrument != "" || len(chargedProjs) > 0 {
			entry := nbt.NewCompound().Set("Slot", nbt.Byte(int8(slot)))
			if meta.Damage > 0 {
				entry.Set("Damage", nbt.Int(meta.Damage))
			}
			if meta.RepairCost > 0 {
				entry.Set("RepairCost", nbt.Int(meta.RepairCost))
			}
			if meta.CustomName != "" {
				entry.Set("CustomName", nbt.String(meta.CustomName))
			}
			if len(meta.Enchantments) > 0 {
				enchComp := nbt.NewCompound()
				for k, lvl := range meta.Enchantments {
					if lvl > 0 {
						enchComp.Set(k, nbt.Int(int32(lvl)))
					}
				}
				entry.Set("Enchantments", enchComp)
			}
			if len(meta.StoredEnchantments) > 0 {
				stEnchComp := nbt.NewCompound()
				for k, lvl := range meta.StoredEnchantments {
					if lvl > 0 {
						stEnchComp.Set(k, nbt.Int(int32(lvl)))
					}
				}
				entry.Set("StoredEnchantments", stEnchComp)
			}
			if len(meta.CanPlaceOn) > 0 {
				cpoElems := make([]nbt.Tag, 0, len(meta.CanPlaceOn))
				for _, b := range NormalizeAdventureBlockEntries(meta.CanPlaceOn) {
					cpoElems = append(cpoElems, nbt.String(b))
				}
				if len(cpoElems) > 0 {
					entry.Set("CanPlaceOn", nbt.List{ElemID: nbt.TagString, Elems: cpoElems})
				}
			}
			if len(meta.CanBreak) > 0 {
				cbElems := make([]nbt.Tag, 0, len(meta.CanBreak))
				for _, b := range NormalizeAdventureBlockEntries(meta.CanBreak) {
					cbElems = append(cbElems, nbt.String(b))
				}
				if len(cbElems) > 0 {
					entry.Set("CanBreak", nbt.List{ElemID: nbt.TagString, Elems: cbElems})
				}
			}
			if hasWB {
				entry.Set("WritableBook", wb.ToNBT())
			}
			if hasWRB {
				entry.Set("WrittenBook", wrb.ToNBT())
			}
			if hasDyed {
				entry.Set("DyedColor", nbt.Int(dyedRGB))
			}
			if instrument != "" {
				entry.Set("Instrument", nbt.String(instrument))
			}
			if len(chargedProjs) > 0 {
				cpElems := make([]nbt.Tag, 0, len(chargedProjs))
				for _, cp := range chargedProjs {
					pc := nbt.NewCompound().
						Set("id", nbt.String(cp.Stack.ResolvedID())).
						Set("count", nbt.Int(cp.Stack.Count))
					if cp.PotionType != "" {
						pc.Set("potion", nbt.String(cp.PotionType))
					}
					if cp.Fireworks != nil {
						if fwc := WriteFireworksNBT(*cp.Fireworks); fwc != nil {
							pc.Set("fireworks", fwc)
						}
					}
					cpElems = append(cpElems, pc)
				}
				entry.Set("ChargedProjectiles", nbt.List{
					ElemID: nbt.TagCompound,
					Elems:  cpElems,
				})
			}
			itemMetaElems = append(itemMetaElems, entry)
		}
	}
	if len(mapElems) > 0 {
		slotMaps = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  mapElems,
		}
	}
	if len(trimElems) > 0 {
		slotArmorTrims = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  trimElems,
		}
	}
	if len(fwElems) > 0 {
		slotFireworks = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  fwElems,
		}
	}
	if len(starElems) > 0 {
		slotFireworkStars = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  starElems,
		}
	}
	if len(lodestoneElems) > 0 {
		slotLodestoneTrackers = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  lodestoneElems,
		}
	}
	if len(itemMetaElems) > 0 {
		slotItemMetas = &nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  itemMetaElems,
		}
	}
	var portalCooldown int32
	var seenCredits bool
	var hasEnteredNether bool
	var enteredNetherPos [3]float64
	if pst := getPlayerPortalState(session); pst != nil {
		pst.mu.Lock()
		portalCooldown = int32(pst.portalCooldown)
		seenCredits = pst.seenCredits
		hasEnteredNether = pst.hasEnteredNether
		enteredNetherPos = [3]float64{pst.enteredOverworldX, pst.enteredOverworldY, pst.enteredOverworldZ}
		pst.mu.Unlock()
	}
	abilities := session.Abilities()
	enderItems := session.EnderChestSlots()
	isDead := session.IsDead()
	deathTicks := session.DeathTicks()
	deathDim, deathPos, hasDeathLoc := session.LastDeathLocation()
	session.mu.RLock()
	defer session.mu.RUnlock()
	return world.PlayerData{
		Dimension:             dim,
		Pos:                   session.position,
		Yaw:                   session.yaw,
		Pitch:                 session.pitch,
		OnGround:              session.onGround,
		GameMode:              session.gameMode,
		Health:                session.health,
		FoodLevel:             session.foodLevel,
		FoodSaturation:        session.foodSaturation,
		FoodExhaustion:        exhaustion,
		FoodTickTimer:         tickTimer,
		XpLevel:               xpLevel,
		XpTotal:               xpTotal,
		XpP:                   xpP,
		XpSeed:                xpSeed,
		SelectedSlot:          session.selectedSlot,
		Inventory:             session.inventory,
		EnderItems:            enderItems,
		SpawnX:                session.spawnX,
		SpawnY:                session.spawnY,
		SpawnZ:                session.spawnZ,
		SpawnYaw:              session.spawnYaw,
		SpawnPitch:            session.spawnPitch,
		SpawnForced:           session.spawnForced,
		SpawnDimension:        session.spawnDimension,
		HasSpawn:              session.hasSpawn,
		Advancements:          advComp,
		RecipeBook:            rbComp,
		ActiveEffects:         effList,
		AbsorptionAmount:      absAmount,
		SlotPotions:           slotPotions,
		SlotMaps:              slotMaps,
		SlotArmorTrims:        slotArmorTrims,
		SlotFireworks:         slotFireworks,
		SlotFireworkStars:     slotFireworkStars,
		SlotLodestoneTrackers: slotLodestoneTrackers,
		SlotItemMetas:         slotItemMetas,
		Abilities:             &abilities,
		WardenSpawnTracker:    wstComp,
		PortalCooldown:        portalCooldown,
		SeenCredits:           seenCredits,
		Dead:                  isDead,
		DeathTime:             int16(deathTicks),
		HasLastDeathLocation:  hasDeathLoc,
		LastDeathDimension:    deathDim,
		LastDeathPos:          deathPos,
		HasPrevGameMode:       session.hasPrevGameMode,
		PrevGameMode:          session.prevGameMode,
		HasEnteredNether:      hasEnteredNether,
		EnteredNetherPos:      enteredNetherPos,
	}
}
