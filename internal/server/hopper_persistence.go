// Hopper container menu UI (MenuTypeHopper = 16), NBT item/block-entity codecs,
// <WorldDir>/hoppers.nbt persistence, and Anvil (.mca) chunk block-entity hooks.

package server

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Hopper Container UI (`MenuTypeHopper` = 16) Hooks for B ---

// OpenHopper opens the 5-slot `minecraft:hopper` container screen at (x, y, z)
// for session, sends `open_screen` + `container_set_content`, awards
// `minecraft:inspect_hopper`, and emits `GameEventContainerOpen`.
func (s *Server) OpenHopper(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	dim := normalizeHopperDim(session.Dimension())
	be := s.GetOrCreateHopper(dim, x, y, z)
	title := "Item Hopper"
	if be != nil && be.CustomName != "" {
		title = be.CustomName
	}

	s.AwardCustomStat(session, StatInspectHopper, 1)
	s.EmitPlayerBlockVibration(session, GameEventContainerOpen, dim, x, y, z, "minecraft:hopper")

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    HopperBlockMenuType,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	carried := tr.carried
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, HopperBlockMenuType, title)); err != nil {
			return cid, err
		}
		slots := s.BuildHopperWindowSlots(session, x, y, z)
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

// BuildHopperWindowSlots constructs the 41-slot window slice for an open block
// hopper at (x, y, z): slots 0..4 are the hopper's 5 slots, 5..31 are main
// inventory (9..35), and 32..40 are hotbar (36..44).
func (s *Server) BuildHopperWindowSlots(session *PlayerSession, x, y, z int) []world.ItemStack {
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = normalizeHopperDim(session.Dimension())
	}
	hSlots := s.HopperSlotsInDimension(dim, x, y, z)
	slots := make([]world.ItemStack, HopperBlockMenuSlotCount)
	copy(slots[0:HopperBlockSlotCount], hSlots[:])
	if session != nil {
		inv := session.Inventory()
		copy(slots[5:32], inv[9:36])
		copy(slots[32:41], inv[36:45])
	}
	return slots
}

// HandleHopperClick processes a container_click packet on an open block hopper
// (`MenuTypeHopper`), updating the hopper's 5 slots and the player's inventory.
func (s *Server) HandleHopperClick(session *PlayerSession, open *OpenContainerState, slot int, button int8, mode int32) error {
	if s == nil || session == nil || open == nil {
		return nil
	}
	if slot == -999 && (mode == ContainerInputPickup || mode == ContainerInputThrow) {
		tr := getContainerTracker(session)
		tr.mu.Lock()
		if !tr.carried.IsEmpty() {
			dropCount := tr.carried.Count
			if button == 1 {
				dropCount = 1
			}
			dropStack := world.NewItemStack(tr.carried.ResolvedItemID(), dropCount)
			rem := tr.carried.Count - dropCount
			if rem <= 0 {
				tr.carried = world.ItemStack{}
			} else {
				tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), rem)
			}
			tr.mu.Unlock()
			snap := session.Snapshot()
			dim := normalizeHopperDim(session.Dimension())
			s.SpawnItemEntityInDimension(dim, snap.X, snap.Y+0.5, snap.Z, dropStack)
			s.RecordItemDropped(session, dropStack.ResolvedID(), dropStack.Count)
			return nil
		}
		tr.mu.Unlock()
		return nil
	}
	if slot < 0 || slot >= HopperBlockMenuSlotCount {
		return nil
	}
	dim := normalizeHopperDim(session.Dimension())
	bx, by, bz := open.BlockX, open.BlockY, open.BlockZ

	tr := getContainerTracker(session)
	tr.mu.Lock()
	slots := s.BuildHopperWindowSlots(session, bx, by, bz)

	switch mode {
	case ContainerInputPickup:
		slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
	case ContainerInputQuickMove:
		if slot < HopperBlockSlotCount {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 32, 41)
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 5, 32)
		} else {
			prevCount := slots[slot].Count
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 0, HopperBlockSlotCount)
			if slots[slot].Count == prevCount && prevCount > 0 {
				if slot >= 5 && slot < 32 {
					slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 32, 41)
				} else if slot >= 32 && slot < 41 {
					slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 5, 32)
				}
			}
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 32 + int(button)
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
		} else if button == 40 {
			offStack := session.InventorySlot(OffHandContainerSlot)
			slots[slot], offStack = offStack, slots[slot]
			session.SetInventorySlot(OffHandContainerSlot, offStack)
		}
	case ContainerInputPickupAll:
		applyPickupAllSlice(slots, &tr.carried, 0)
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), MaxItemStackSize)
		}
	case ContainerInputThrow:
		if !slots[slot].IsEmpty() {
			dropCount := int32(1)
			if button == 1 {
				dropCount = slots[slot].Count
			}
			dropStack := world.NewItemStack(slots[slot].ResolvedItemID(), dropCount)
			rem := slots[slot].Count - dropCount
			if rem <= 0 {
				slots[slot] = world.ItemStack{}
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			s.SpawnItemEntityInDimension(dim, snap.X, snap.Y+0.5, snap.Z, dropStack)
			s.RecordItemDropped(session, dropStack.ResolvedID(), dropStack.Count)
		}
	}

	for i := 0; i < HopperBlockSlotCount; i++ {
		s.SetHopperSlotInDimension(dim, bx, by, bz, i, slots[i])
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[5+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[32+i])
	}
	tr.mu.Unlock()

	s.TriggerInventoryChanged(session)
	s.UnlockRecipesForInventory(session)
	return s.SyncHopperViewers(session, bx, by, bz)
}

// SyncHopperViewers synchronizes the open hopper container screen for all
// players currently viewing the block hopper at (bx, by, bz).
func (s *Server) SyncHopperViewers(actor *PlayerSession, bx, by, bz int) error {
	if s == nil {
		return nil
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	var firstErr error
	for _, sess := range sessions {
		if sess == nil || sess.send == nil {
			continue
		}
		open := sess.OpenContainer()
		if open != nil && open.MenuType == HopperBlockMenuType &&
			open.BlockX == bx && open.BlockY == by && open.BlockZ == bz {
			slots := s.BuildHopperWindowSlots(sess, bx, by, bz)
			stateID := sess.NextContainerStateID()
			if err := sess.send(protocol.PlayContainerSetContent, EncodeContainerContent(open.ContainerID, stateID, slots, sess.CarriedItem())); err != nil && firstErr == nil {
				firstErr = err
			}
		} else if sess == actor {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// --- Hopper Persistence (`<WorldDir>/hoppers.nbt` & Chunk Block Entities NBT) ---

func (s *Server) hoppersFilePath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "hoppers.nbt")
}

func encodeHopperItemComponents(base *nbt.Compound, meta ItemMeta, potion string, shulker *[ChestSlotCount]world.ItemStack) *nbt.Compound {
	var comp *nbt.Compound
	if base != nil {
		comp = world.CloneNBTCompound(base)
	}
	ensureComp := func() *nbt.Compound {
		if comp == nil {
			comp = nbt.NewCompound()
		}
		return comp
	}
	if potion != "" {
		c := ensureComp()
		var potComp *nbt.Compound
		if existingTag, ok := c.Get("minecraft:potion_contents"); ok {
			if existing, ok := existingTag.(*nbt.Compound); ok && existing != nil {
				potComp = world.CloneNBTCompound(existing)
			}
		}
		if potComp == nil {
			potComp = nbt.NewCompound()
		}
		potComp.Set("potion", nbt.String(canonicalResourceName(potion)))
		c.Set("minecraft:potion_contents", potComp)
	}
	if meta.Damage > 0 {
		ensureComp().Set("minecraft:damage", nbt.Int(meta.Damage))
	}
	if meta.CustomName != "" {
		c := ensureComp()
		if _, has := c.Get("minecraft:custom_name"); !has {
			c.Set("minecraft:custom_name", nbt.String(meta.CustomName))
		}
	}
	if meta.RepairCost > 0 {
		ensureComp().Set("minecraft:repair_cost", nbt.Int(meta.RepairCost))
	}
	if len(meta.Enchantments) > 0 {
		keys := make([]string, 0, len(meta.Enchantments))
		for id, lvl := range meta.Enchantments {
			if lvl > 0 {
				keys = append(keys, canonicalResourceName(id))
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			enchComp := nbt.NewCompound()
			for _, id := range keys {
				lvl := meta.Enchantments[id]
				if lvl <= 0 {
					lvl = meta.Enchantments[strings.TrimPrefix(id, "minecraft:")]
				}
				if lvl > 0 {
					enchComp.Set(id, nbt.Int(int32(lvl)))
				}
			}
			if enchComp.Len() > 0 {
				ensureComp().Set("minecraft:enchantments", enchComp)
			}
		}
	}
	if len(meta.StoredEnchantments) > 0 {
		keys := make([]string, 0, len(meta.StoredEnchantments))
		for id, lvl := range meta.StoredEnchantments {
			if lvl > 0 {
				keys = append(keys, canonicalResourceName(id))
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			storedComp := nbt.NewCompound()
			for _, id := range keys {
				lvl := meta.StoredEnchantments[id]
				if lvl <= 0 {
					lvl = meta.StoredEnchantments[strings.TrimPrefix(id, "minecraft:")]
				}
				if lvl > 0 {
					storedComp.Set(id, nbt.Int(int32(lvl)))
				}
			}
			if storedComp.Len() > 0 {
				ensureComp().Set("minecraft:stored_enchantments", storedComp)
			}
		}
	}
	if shulker != nil {
		var containerSlots []nbt.Tag
		for sIdx := 0; sIdx < ChestSlotCount; sIdx++ {
			sst := shulker[sIdx]
			if sst.IsEmpty() || sst.Count <= 0 {
				continue
			}
			slotComp := nbt.NewCompound()
			slotComp.Set("slot", nbt.Int(int32(sIdx)))
			itemComp := nbt.NewCompound()
			itemComp.Set("id", nbt.String(sst.ResolvedID()))
			itemComp.Set("count", nbt.Int(sst.Count))
			slotComp.Set("item", itemComp)
			containerSlots = append(containerSlots, slotComp)
		}
		if len(containerSlots) > 0 {
			ensureComp().Set("minecraft:container", nbt.List{ElemID: nbt.TagCompound, Elems: containerSlots})
		}
	}
	if comp != nil && comp.Len() == 0 {
		return nil
	}
	return comp
}

func decodeHopperItemComponents(itComp *nbt.Compound) (comp *nbt.Compound, meta ItemMeta, potion string, shulker *[ChestSlotCount]world.ItemStack) {
	if itComp == nil {
		return nil, ItemMeta{}, "", nil
	}
	meta = decodeItemMetaFromNBT(itComp)
	if pot, ok := nbtGetString(itComp, "Potion"); ok && pot != "" {
		potion = strings.TrimPrefix(canonicalResourceName(pot), "minecraft:")
	}
	if rawCompTag, ok := itComp.Get("components"); ok {
		if rawComp, ok := rawCompTag.(*nbt.Compound); ok && rawComp != nil {
			comp = world.CloneNBTCompound(rawComp)
			if potTag, ok := rawComp.Get("minecraft:potion_contents"); ok && potTag != nil {
				switch pv := potTag.(type) {
				case *nbt.Compound:
					if pStr, ok := nbtGetString(pv, "potion"); ok && pStr != "" {
						potion = strings.TrimPrefix(canonicalResourceName(pStr), "minecraft:")
					}
				case nbt.String:
					if string(pv) != "" {
						potion = strings.TrimPrefix(canonicalResourceName(string(pv)), "minecraft:")
					}
				}
			}
			if dmg, ok := nbtGetInt(rawComp, "minecraft:damage"); ok && dmg > 0 {
				meta.Damage = dmg
			}
			if cnameTag, ok := rawComp.Get("minecraft:custom_name"); ok {
				if cname := world.ExtractCustomNameFromNBTTag(cnameTag); cname != "" {
					meta.CustomName = cname
				}
			}
			if rc, ok := nbtGetInt(rawComp, "minecraft:repair_cost"); ok && rc > 0 {
				meta.RepairCost = rc
			}
			if enchTag, ok := rawComp.Get("minecraft:enchantments"); ok {
				if enchComp, ok := enchTag.(*nbt.Compound); ok && enchComp != nil {
					levelsComp := enchComp
					if subTag, ok := enchComp.Get("levels"); ok {
						if sub, ok := subTag.(*nbt.Compound); ok && sub != nil {
							levelsComp = sub
						}
					}
					for _, k := range levelsComp.Keys() {
						if lvl, ok := nbtGetInt(levelsComp, k); ok && lvl > 0 {
							if meta.Enchantments == nil {
								meta.Enchantments = make(map[string]int)
							}
							meta.Enchantments[canonicalResourceName(k)] = int(lvl)
						}
					}
				}
			}
			if storedTag, ok := rawComp.Get("minecraft:stored_enchantments"); ok {
				if storedComp, ok := storedTag.(*nbt.Compound); ok && storedComp != nil {
					levelsComp := storedComp
					if subTag, ok := storedComp.Get("levels"); ok {
						if sub, ok := subTag.(*nbt.Compound); ok && sub != nil {
							levelsComp = sub
						}
					}
					for _, k := range levelsComp.Keys() {
						if lvl, ok := nbtGetInt(levelsComp, k); ok && lvl > 0 {
							if meta.StoredEnchantments == nil {
								meta.StoredEnchantments = make(map[string]int)
							}
							meta.StoredEnchantments[canonicalResourceName(k)] = int(lvl)
						}
					}
				}
			}
			if contElems, ok := nbtGetListElems(rawComp, "minecraft:container"); ok && len(contElems) > 0 {
				var sh [ChestSlotCount]world.ItemStack
				hasSh := false
				for _, ce := range contElems {
					sc, ok := ce.(*nbt.Compound)
					if !ok || sc == nil {
						continue
					}
					sIdx32, _ := nbtGetInt(sc, "slot")
					sIdx := int(sIdx32)
					if sIdx < 0 || sIdx >= ChestSlotCount {
						continue
					}
					if itemSubTag, ok := sc.Get("item"); ok {
						if itemSub, ok := itemSubTag.(*nbt.Compound); ok && itemSub != nil {
							sID, _ := nbtGetString(itemSub, "id")
							sCnt, _ := nbtGetInt(itemSub, "count")
							if sID != "" && sCnt > 0 {
								sh[sIdx] = world.NewNamedItemStack(sID, sCnt)
								hasSh = true
							}
						}
					}
				}
				if hasSh {
					shulker = &sh
				}
			}
		}
	}
	if shulker == nil {
		if shElems, ok := nbtGetListElems(itComp, "ShulkerItems"); ok && len(shElems) > 0 {
			var sh [ChestSlotCount]world.ItemStack
			hasSh := false
			for _, shElem := range shElems {
				sc, ok := shElem.(*nbt.Compound)
				if !ok || sc == nil {
					continue
				}
				sb, _ := nbtGetByte(sc, "Slot")
				sIdx := int(uint8(sb))
				if sIdx < 0 || sIdx >= ChestSlotCount {
					continue
				}
				sID, _ := nbtGetString(sc, "id")
				sCnt, _ := nbtGetInt(sc, "count")
				if sID != "" && sCnt > 0 {
					sh[sIdx] = world.NewNamedItemStack(sID, sCnt)
					hasSh = true
				}
			}
			if hasSh {
				shulker = &sh
			}
		}
	}
	return comp, meta, potion, shulker
}

// EncodeHopperBlockEntityNBT serializes a HopperBlockEntity into a vanilla 26.1.2
// block_entities NBT compound (`id: "minecraft:hopper"`, `x`, `y`, `z`,
// `keepPacked`, `Items` or `LootTable`/`LootTableSeed`, `TransferCooldown`,
// optional `CustomName` and `lock`).
func EncodeHopperBlockEntityNBT(be *HopperBlockEntity) *nbt.Compound {
	c := nbt.NewCompound()
	if be == nil {
		return c
	}
	c.Set("id", nbt.String("minecraft:hopper"))
	c.Set("x", nbt.Int(int32(be.X)))
	c.Set("y", nbt.Int(int32(be.Y)))
	c.Set("z", nbt.Int(int32(be.Z)))
	c.Set("keepPacked", nbt.Byte(0))
	if be.CustomNameTag != nil {
		c.Set("CustomName", world.CloneNBTTag(be.CustomNameTag))
	} else if be.CustomName != "" {
		c.Set("CustomName", nbt.String(be.CustomName))
	}
	if be.LockTag != nil {
		c.Set("lock", world.CloneNBTTag(be.LockTag))
	} else if be.Lock != "" {
		c.Set("lock", nbt.String(be.Lock))
	}

	if be.LootTable != "" {
		c.Set("LootTable", nbt.String(be.LootTable))
		if be.LootTableSeed != 0 {
			c.Set("LootTableSeed", nbt.Long(be.LootTableSeed))
		}
	} else {
		var items []nbt.Tag
		for slot := 0; slot < HopperBlockSlotCount; slot++ {
			st := be.Slots[slot]
			if st.IsEmpty() || st.Count <= 0 {
				continue
			}
			it := nbt.NewCompound()
			it.Set("Slot", nbt.Byte(int8(slot)))
			it.Set("id", nbt.String(st.ResolvedID()))
			it.Set("count", nbt.Int(st.Count))
			if comp := encodeHopperItemComponents(be.SlotComponents[slot], be.SlotMeta[slot], be.SlotPotions[slot], be.SlotShulker[slot]); comp != nil {
				it.Set("components", comp)
			}
			items = append(items, it)
		}
		c.Set("Items", nbt.List{ElemID: nbt.TagCompound, Elems: items})
	}
	c.Set("TransferCooldown", nbt.Int(int32(be.TransferCooldown)))
	return c
}

// DecodeHopperBlockEntityNBT deserializes a HopperBlockEntity from an NBT compound.
func DecodeHopperBlockEntityNBT(c *nbt.Compound, fallbackDim string) (*HopperBlockEntity, bool) {
	if c == nil {
		return nil, false
	}
	idStr, _ := nbtGetString(c, "id")
	if idStr != "" && canonicalResourceName(idStr) != "minecraft:hopper" {
		return nil, false
	}
	dim, _ := nbtGetString(c, "Dimension")
	if dim == "" {
		dim, _ = nbtGetString(c, "dimension")
	}
	if dim == "" {
		dim = fallbackDim
	}
	normDim := normalizeHopperDim(dim)
	x, _ := nbtGetInt(c, "x")
	y, _ := nbtGetInt(c, "y")
	z, _ := nbtGetInt(c, "z")
	cd := int32(-1)
	if v, ok := nbtGetInt(c, "TransferCooldown"); ok {
		cd = v
	}

	var customName string
	var customNameTag nbt.Tag
	if rawName, ok := c.Get("CustomName"); ok && rawName != nil {
		customNameTag = world.CloneNBTTag(rawName)
		customName = world.ExtractCustomNameFromNBTTag(rawName)
	}
	var lockStr string
	var lockTag nbt.Tag
	if rawLock, ok := c.Get("lock"); ok && rawLock != nil {
		lockTag = world.CloneNBTTag(rawLock)
		lockStr = world.ExtractLockStringFromNBTTag(rawLock)
	} else if rawLockUpper, ok := c.Get("Lock"); ok && rawLockUpper != nil {
		lockTag = world.CloneNBTTag(rawLockUpper)
		lockStr = world.ExtractLockStringFromNBTTag(rawLockUpper)
	}

	lootTable, _ := nbtGetString(c, "LootTable")
	var lootTableSeed int64
	if rawSeed, ok := c.Get("LootTableSeed"); ok {
		if seedTag, ok := rawSeed.(nbt.Long); ok {
			lootTableSeed = int64(seedTag)
		}
	}

	be := &HopperBlockEntity{
		Dimension:        normDim,
		X:                int(x),
		Y:                int(y),
		Z:                int(z),
		TransferCooldown: int(cd),
		CustomName:       customName,
		CustomNameTag:    customNameTag,
		Lock:             lockStr,
		LockTag:          lockTag,
		LootTable:        lootTable,
		LootTableSeed:    lootTableSeed,
	}
	if lootTable == "" {
		if itemElems, ok := nbtGetListElems(c, "Items"); ok {
			for _, itElem := range itemElems {
				itComp, ok := itElem.(*nbt.Compound)
				if !ok || itComp == nil {
					continue
				}
				slotByte, ok := nbtGetByte(itComp, "Slot")
				if !ok {
					continue
				}
				slotIdx := int(uint8(slotByte))
				if slotIdx < 0 || slotIdx >= HopperBlockSlotCount {
					continue
				}
				itemID, _ := nbtGetString(itComp, "id")
				count, _ := nbtGetInt(itComp, "count")
				if count <= 0 {
					if bCount, ok := nbtGetByte(itComp, "Count"); ok {
						count = int32(bCount)
					}
				}
				if itemID == "" || count <= 0 {
					continue
				}
				_ = DefaultRecipeBook()
				be.Slots[slotIdx] = world.NewNamedItemStack(itemID, count)
				comp, meta, potion, shulker := decodeHopperItemComponents(itComp)
				be.SlotComponents[slotIdx] = comp
				be.SlotMeta[slotIdx] = meta
				be.SlotPotions[slotIdx] = potion
				be.SlotShulker[slotIdx] = shulker
			}
		}
	}
	return be, true
}

// SaveHoppersToNBT serializes all tracked hoppers and pending composter ticks into an NBT root compound.
func (s *Server) SaveHoppersToNBT() *nbt.Compound {
	root := nbt.NewCompound()
	if s == nil {
		return root
	}
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureHoppersLoadedLocked(hs)
	keys := make([]hopperBlockKey, 0, len(hs.hoppers))
	for k, be := range hs.hoppers {
		if be != nil && (!be.IsEmpty() || be.TransferCooldown > 0 || be.CustomName != "" || be.CustomNameTag != nil || be.Lock != "" || be.LockTag != nil || be.LootTable != "") {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].dim != keys[j].dim {
			return keys[i].dim < keys[j].dim
		}
		if keys[i].x != keys[j].x {
			return keys[i].x < keys[j].x
		}
		if keys[i].y != keys[j].y {
			return keys[i].y < keys[j].y
		}
		return keys[i].z < keys[j].z
	})
	elems := make([]nbt.Tag, 0, len(keys))
	for _, k := range keys {
		comp := EncodeHopperBlockEntityNBT(hs.hoppers[k])
		if k.dim != "" && k.dim != world.DimensionOverworld {
			comp.Set("Dimension", nbt.String(k.dim))
		}
		elems = append(elems, comp)
	}

	compKeys := make([]hopperBlockKey, 0, len(hs.composterPending))
	for k := range hs.composterPending {
		compKeys = append(compKeys, k)
	}
	sort.Slice(compKeys, func(i, j int) bool {
		if compKeys[i].dim != compKeys[j].dim {
			return compKeys[i].dim < compKeys[j].dim
		}
		if compKeys[i].x != compKeys[j].x {
			return compKeys[i].x < compKeys[j].x
		}
		if compKeys[i].y != compKeys[j].y {
			return compKeys[i].y < compKeys[j].y
		}
		return compKeys[i].z < compKeys[j].z
	})
	var compElems []nbt.Tag
	for _, k := range compKeys {
		ticks := hs.composterPending[k]
		if ticks <= 0 {
			continue
		}
		cc := nbt.NewCompound()
		cc.Set("Dimension", nbt.String(k.dim))
		cc.Set("x", nbt.Int(int32(k.x)))
		cc.Set("y", nbt.Int(int32(k.y)))
		cc.Set("z", nbt.Int(int32(k.z)))
		cc.Set("Ticks", nbt.Int(int32(ticks)))
		compElems = append(compElems, cc)
	}
	hs.mu.Unlock()

	root.Set("Hoppers", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
	if len(compElems) > 0 {
		root.Set("ComposterPending", nbt.List{ElemID: nbt.TagCompound, Elems: compElems})
	}
	return root
}

// LoadHoppersFromNBT restores hoppers and pending composter ticks from an NBT compound produced by SaveHoppersToNBT.
func (s *Server) LoadHoppersFromNBT(root *nbt.Compound) int {
	if s == nil || root == nil {
		return 0
	}
	hs := s.hopperState()
	hs.mu.Lock()
	loaded := 0
	var dims []string
	if listElems, ok := nbtGetListElems(root, "Hoppers"); ok {
		for _, elem := range listElems {
			c, ok := elem.(*nbt.Compound)
			if !ok || c == nil {
				continue
			}
			be, ok := DecodeHopperBlockEntityNBT(c, world.DimensionOverworld)
			if !ok || be == nil {
				continue
			}
			hs.hoppers[hopperBlockKey{dim: be.Dimension, x: be.X, y: be.Y, z: be.Z}] = be
			hs.loadedChunk[hopperChunkKey{dim: be.Dimension, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}] = true
			dims = append(dims, be.Dimension)
			loaded++
		}
	}
	if compElems, ok := nbtGetListElems(root, "ComposterPending"); ok {
		for _, elem := range compElems {
			cc, ok := elem.(*nbt.Compound)
			if !ok || cc == nil {
				continue
			}
			dim, _ := nbtGetString(cc, "Dimension")
			x, _ := nbtGetInt(cc, "x")
			y, _ := nbtGetInt(cc, "y")
			z, _ := nbtGetInt(cc, "z")
			ticks, _ := nbtGetInt(cc, "Ticks")
			if ticks <= 0 {
				ticks = 20
			}
			hs.composterPending[hopperBlockKey{dim: normalizeHopperDim(dim), x: int(x), y: int(y), z: int(z)}] = int(ticks)
		}
	}
	hs.mu.Unlock()
	for _, d := range dims {
		s.BindNoteBlockAndJukeboxRedstone(d)
	}
	return loaded
}

// SaveChunkHoppers writes all hoppers in chunk (cx, cz) of dim into the chunk's
// `block_entities` NBT list and persists the chunk if backed by a Store.
func (s *Server) SaveChunkHoppers(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := normalizeHopperDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	comps := s.ChunkHopperBlockEntitiesNBT(normDim, cx, cz)
	return cache.SaveChunkBlockEntities(cx, cz, isHopperBlockEntityID, comps)
}

// SaveHoppers persists all hoppers to chunk `block_entities` and `<WorldDir>/hoppers.nbt`.
func (s *Server) SaveHoppers() error {
	if s == nil {
		return nil
	}
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureHoppersLoadedLocked(hs)
	chunks := make(map[hopperChunkKey]struct{})
	for k := range hs.hoppers {
		chunks[hopperChunkKey{dim: k.dim, cx: int32(k.x >> 4), cz: int32(k.z >> 4)}] = struct{}{}
	}
	hs.mu.Unlock()
	for ck := range chunks {
		_ = s.SaveChunkHoppers(ck.dim, ck.cx, ck.cz)
	}

	path := s.hoppersFilePath()
	if path == "" {
		return nil
	}
	root := s.SaveHoppersToNBT()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644)
}

// LoadHoppers loads all persisted hoppers from chunk `block_entities` and `<WorldDir>/hoppers.nbt`.
func (s *Server) LoadHoppers() error {
	if s == nil {
		return nil
	}
	hs := s.hopperState()
	hs.mu.Lock()
	hs.loadedStore = false
	s.ensureHoppersLoadedLocked(hs)
	hs.mu.Unlock()

	path := s.hoppersFilePath()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, parsedTag, err := nbt.UnmarshalNamed(data)
	if err != nil {
		return err
	}
	if root, ok := parsedTag.(*nbt.Compound); ok {
		s.LoadHoppersFromNBT(root)
	}
	return nil
}

// ChunkHopperBlockEntitiesNBT returns vanilla `block_entities` NBT compounds
// for all hoppers in chunk (cx, cz) of dim.
func (s *Server) ChunkHopperBlockEntitiesNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	defer hs.mu.Unlock()
	s.ensureChunkHoppersLoadedLocked(hs, normDim, cx, cz)
	var keys []hopperBlockKey
	for k, be := range hs.hoppers {
		if k.dim != normDim || be == nil {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].y != keys[j].y {
			return keys[i].y < keys[j].y
		}
		if keys[i].x != keys[j].x {
			return keys[i].x < keys[j].x
		}
		return keys[i].z < keys[j].z
	})
	out := make([]*nbt.Compound, 0, len(keys))
	for _, k := range keys {
		out = append(out, EncodeHopperBlockEntityNBT(hs.hoppers[k]))
	}
	return out
}

// UnloadChunkHoppers saves all hoppers in chunk (cx, cz) of dim into the chunk's
// `block_entities` NBT list, removes them from runtime memory, and returns their
// serialized `block_entities` NBT compounds.
func (s *Server) UnloadChunkHoppers(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := normalizeHopperDim(dim)
	out := s.ChunkHopperBlockEntitiesNBT(normDim, cx, cz)
	if cache := s.DimensionChunks(normDim); cache != nil {
		_ = cache.SaveChunkBlockEntities(cx, cz, isHopperBlockEntityID, out)
	}
	hs := s.hopperState()
	hs.mu.Lock()
	defer hs.mu.Unlock()
	for k := range hs.hoppers {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			delete(hs.hoppers, k)
		}
	}
	for k := range hs.composterPending {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			delete(hs.composterPending, k)
		}
	}
	hs.loadedChunk[hopperChunkKey{dim: normDim, cx: cx, cz: cz}] = true
	return out
}

// ReloadChunkHoppers reloads hoppers in chunk (cx, cz) of dim from the chunk's
// `block_entities` NBT list.
func (s *Server) ReloadChunkHoppers(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	defer hs.mu.Unlock()
	for k := range hs.hoppers {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			delete(hs.hoppers, k)
		}
	}
	delete(hs.loadedChunk, hopperChunkKey{dim: normDim, cx: cx, cz: cz})
	s.ensureChunkHoppersLoadedLocked(hs, normDim, cx, cz)
	return nil
}

// LoadChunkHopperBlockEntitiesNBT loads hopper block entities from a chunk's
// `block_entities` NBT list.
func (s *Server) LoadChunkHopperBlockEntitiesNBT(dim string, list []*nbt.Compound) int {
	if s == nil || len(list) == 0 {
		return 0
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	loaded := 0
	for _, c := range list {
		be, ok := DecodeHopperBlockEntityNBT(c, normDim)
		if !ok || be == nil {
			continue
		}
		hs.hoppers[hopperBlockKey{dim: be.Dimension, x: be.X, y: be.Y, z: be.Z}] = be
		hs.loadedChunk[hopperChunkKey{dim: be.Dimension, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}] = true
		loaded++
	}
	hs.mu.Unlock()
	if loaded > 0 {
		s.BindNoteBlockAndJukeboxRedstone(normDim)
	}
	return loaded
}
