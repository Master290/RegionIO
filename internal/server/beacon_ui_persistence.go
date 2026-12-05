package server

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// EncodeBeaconMenuEffectData encodes a status effect ID into the int16 value
// sent in BeaconMenu's ContainerSetData slots 1 and 2, matching vanilla
// BeaconMenu.encodeEffect: 0 when empty, or RegistryIndex + 1 when set.
func EncodeBeaconMenuEffectData(effectID string) int16 {
	if effectID == "" {
		return 0
	}
	def, ok := DefaultMobEffectRegistry().ByID(effectID)
	if !ok || def == nil {
		return 0
	}
	return int16(def.RegistryIndex + 1)
}

// DecodeBeaconMenuEffectData decodes the 1-indexed int16 value from BeaconMenu
// ContainerSetData back to a canonical effect ID ("" when <= 0).
func DecodeBeaconMenuEffectData(encoded int16) string {
	if encoded <= 0 {
		return ""
	}
	def, ok := DefaultMobEffectRegistry().ByIndex(int32(encoded - 1))
	if !ok || def == nil {
		return ""
	}
	return def.ID
}

// EncodeSetBeaconPacket encodes a protocol 775 ServerboundSetBeaconPacket (0x34):
//   - hasPrimary (bool) + [primary effect 0-indexed registry VarInt]
//   - hasSecondary (bool) + [secondary effect 0-indexed registry VarInt]
func EncodeSetBeaconPacket(primaryEffectID, secondaryEffectID string) []byte {
	w := protocol.NewWriter(12)
	if def, ok := DefaultMobEffectRegistry().ByID(primaryEffectID); ok && def != nil && primaryEffectID != "" {
		w.Bool(true)
		w.VarInt(def.RegistryIndex)
	} else {
		w.Bool(false)
	}
	if def, ok := DefaultMobEffectRegistry().ByID(secondaryEffectID); ok && def != nil && secondaryEffectID != "" {
		w.Bool(true)
		w.VarInt(def.RegistryIndex)
	} else {
		w.Bool(false)
	}
	return w.Bytes()
}

// DecodeSetBeaconPacket parses a protocol 775 ServerboundSetBeaconPacket (0x34)
// and returns the canonical primary and secondary effect IDs (or "" when unset).
func DecodeSetBeaconPacket(r *protocol.Reader) (primaryEffectID, secondaryEffectID string, err error) {
	if r == nil {
		return "", "", errors.New("server: nil reader for set_beacon packet")
	}
	hasPrimary, err := r.Bool()
	if err != nil {
		return "", "", err
	}
	if hasPrimary {
		idx, err := r.VarInt()
		if err != nil {
			return "", "", err
		}
		if def, ok := DefaultMobEffectRegistry().ByIndex(idx); ok && def != nil {
			primaryEffectID = def.ID
		}
	}
	hasSecondary, err := r.Bool()
	if err != nil {
		return primaryEffectID, "", err
	}
	if hasSecondary {
		idx, err := r.VarInt()
		if err != nil {
			return primaryEffectID, "", err
		}
		if def, ok := DefaultMobEffectRegistry().ByIndex(idx); ok && def != nil {
			secondaryEffectID = def.ID
		}
	}
	return primaryEffectID, secondaryEffectID, nil
}

// --- Beacon Block Entity NBT Serialization ---

func isValidBeaconEffect2612(effectID string) bool {
	switch canonicalEffectID(effectID) {
	case "minecraft:speed",
		"minecraft:haste",
		"minecraft:resistance",
		"minecraft:jump_boost",
		"minecraft:strength",
		"minecraft:regeneration":
		return true
	default:
		return false
	}
}

// ToUpdateTagNBT returns the vanilla 26.1.2 BeaconBlockEntity.getUpdateTag payload
// (saveCustomOnly: primary_effect, secondary_effect, Levels, CustomName, lock).
func (b BeaconBlockEntity) ToUpdateTagNBT() *nbt.Compound {
	comp := nbt.NewCompound()
	if b.PrimaryEffect != "" && isValidBeaconEffect2612(b.PrimaryEffect) {
		comp.Set("primary_effect", nbt.String(canonicalEffectID(b.PrimaryEffect)))
	}
	if b.SecondaryEffect != "" && isValidBeaconEffect2612(b.SecondaryEffect) {
		comp.Set("secondary_effect", nbt.String(canonicalEffectID(b.SecondaryEffect)))
	}
	comp.Set("Levels", nbt.Int(int32(b.Levels)))
	if b.CustomNameTag != nil {
		comp.Set("CustomName", world.CloneNBTTag(b.CustomNameTag))
	} else if b.CustomName != "" {
		comp.Set("CustomName", nbt.String(b.CustomName))
	}
	if b.LockTag != nil {
		comp.Set("lock", world.CloneNBTTag(b.LockTag))
	} else if b.Lock != "" {
		comp.Set("lock", nbt.NewCompound().Set(
			"components",
			nbt.NewCompound().Set("minecraft:custom_name", nbt.String(b.Lock)),
		))
	}
	return comp
}

// EncodeBeaconBlockEntityNBT serializes b into an exact vanilla 26.1.2
// block_entities NBT compound (`id: "minecraft:beacon"`, `x`, `y`, `z`, `keepPacked`,
// `Levels`, plus optional `primary_effect`, `secondary_effect`, `CustomName`, `lock`).
func EncodeBeaconBlockEntityNBT(b BeaconBlockEntity) *nbt.Compound {
	comp := nbt.NewCompound().
		Set("id", nbt.String("minecraft:beacon")).
		Set("x", nbt.Int(int32(b.X))).
		Set("y", nbt.Int(int32(b.Y))).
		Set("z", nbt.Int(int32(b.Z))).
		Set("keepPacked", nbt.Byte(0))
	upd := b.ToUpdateTagNBT()
	for _, k := range upd.Keys() {
		if v, ok := upd.Get(k); ok {
			comp.Set(k, v)
		}
	}
	return comp
}

// ToNBT is a convenience method returning EncodeBeaconBlockEntityNBT(b).
func (b BeaconBlockEntity) ToNBT() *nbt.Compound {
	return EncodeBeaconBlockEntityNBT(b)
}

// DecodeBeaconBlockEntityNBT parses a BeaconBlockEntity from a vanilla 26.1.2 NBT compound.
func DecodeBeaconBlockEntityNBT(comp *nbt.Compound) (BeaconBlockEntity, bool) {
	if comp == nil {
		return BeaconBlockEntity{}, false
	}
	b := BeaconBlockEntity{
		ID:        "minecraft:beacon",
		Dimension: world.DimensionOverworld,
	}
	if v, ok := comp.Get("id"); ok {
		if s, ok := v.(nbt.String); ok && string(s) != "" {
			if canonicalBeaconResource(string(s)) != "minecraft:beacon" {
				return BeaconBlockEntity{}, false
			}
			b.ID = "minecraft:beacon"
		}
	}
	if v, ok := comp.Get("Dimension"); ok {
		if s, ok := v.(nbt.String); ok && string(s) != "" {
			b.Dimension = world.NormalizeDimension(string(s))
		}
	}
	if v, ok := comp.Get("x"); ok {
		if iv, ok := v.(nbt.Int); ok {
			b.X = int(iv)
		}
	}
	if v, ok := comp.Get("y"); ok {
		if iv, ok := v.(nbt.Int); ok {
			b.Y = int(iv)
		}
	}
	if v, ok := comp.Get("z"); ok {
		if iv, ok := v.(nbt.Int); ok {
			b.Z = int(iv)
		}
	}
	if v, ok := comp.Get("Levels"); ok {
		if iv, ok := v.(nbt.Int); ok {
			lvl := int(iv)
			if lvl < 0 {
				lvl = 0
			} else if lvl > BeaconMaxLevel {
				lvl = BeaconMaxLevel
			}
			b.Levels = lvl
		}
	}
	// Vanilla 26.1.2 BeaconBlockEntity.loadEffect reads ONLY string ResourceLocation
	// keys "primary_effect" and "secondary_effect" validated against VALID_EFFECTS
	// (never legacy numeric IDs).
	if v, ok := comp.Get("primary_effect"); ok {
		if s, ok := v.(nbt.String); ok && string(s) != "" && isValidBeaconEffect2612(string(s)) {
			b.PrimaryEffect = canonicalEffectID(string(s))
		}
	}
	if v, ok := comp.Get("secondary_effect"); ok {
		if s, ok := v.(nbt.String); ok && string(s) != "" && isValidBeaconEffect2612(string(s)) {
			b.SecondaryEffect = canonicalEffectID(string(s))
		}
	}
	if v, ok := comp.Get("CustomName"); ok && v != nil {
		b.CustomNameTag = world.CloneNBTTag(v)
		b.CustomName = decodeChatComponentTagCompat(v).PlainText()
	}
	if v, ok := comp.Get("lock"); ok && v != nil {
		b.LockTag = world.CloneNBTTag(v)
		switch lv := v.(type) {
		case nbt.String:
			b.Lock = string(lv)
		case *nbt.Compound:
			if lv != nil {
				if comps, okC := nbtCompoundTag(lv, "components"); okC && comps != nil {
					if cn, hasCN := comps.Get("minecraft:custom_name"); hasCN {
						b.Lock = decodeChatComponentTagCompat(cn).PlainText()
					}
				}
			}
		}
	}
	if v, ok := comp.Get("TickCounter"); ok {
		if iv, ok := v.(nbt.Int); ok && iv >= 0 {
			b.TickCounter = int(iv)
		}
	}
	return b, true
}

// BeaconFromNBT parses a *BeaconBlockEntity from an NBT compound.
func BeaconFromNBT(comp *nbt.Compound) (*BeaconBlockEntity, bool) {
	b, ok := DecodeBeaconBlockEntityNBT(comp)
	if !ok {
		return nil, false
	}
	return &b, true
}

func (s *Server) beaconsFilePath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "region", "beacons.nbt")
}

func (s *Server) ensureBeaconsLoadedLocked(bs *serverBeaconState) {
	if bs.loaded {
		return
	}
	bs.loaded = true
	path := s.beaconsFilePath()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return
	}
	root, ok := tag.(*nbt.Compound)
	if !ok {
		return
	}
	listTag, ok := root.Get("block_entities")
	if !ok {
		return
	}
	list, ok := listTag.(nbt.List)
	if !ok {
		return
	}
	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok {
			continue
		}
		if b, ok := DecodeBeaconBlockEntityNBT(comp); ok {
			key := beaconKey{dim: b.Dimension, x: b.X, y: b.Y, z: b.Z}
			if _, exists := bs.beacons[key]; !exists {
				cp := b.Clone()
				bs.beacons[key] = &cp
				bs.entriesGen++
			}
		}
	}
}

// LoadBeacons reloads persisted beacon block entities from <WorldDir>/region/beacons.nbt.
func (s *Server) LoadBeacons() error {
	if s == nil {
		return nil
	}
	bs := s.beaconState()
	bs.mu.Lock()
	defer bs.mu.Unlock()
	bs.loaded = false
	s.ensureBeaconsLoadedLocked(bs)
	return nil
}

// SaveBeacons flushes all active beacon block entities to <WorldDir>/region/beacons.nbt.
func (s *Server) SaveBeacons() error {
	if s == nil {
		return nil
	}
	path := s.beaconsFilePath()
	if path == "" {
		return nil
	}
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	keys := make([]beaconKey, 0, len(bs.beacons))
	for k := range bs.beacons {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareBeaconKey)
	elems := make([]nbt.Tag, 0, len(keys))
	for _, k := range keys {
		b := bs.beacons[k]
		if b == nil {
			continue
		}
		comp := EncodeBeaconBlockEntityNBT(*b)
		if k.dim != "" && k.dim != world.DimensionOverworld {
			comp.Set("Dimension", nbt.String(k.dim))
		}
		elems = append(elems, comp)
	}
	bs.mu.Unlock()

	elemID := byte(nbt.TagCompound)
	if len(elems) == 0 {
		elemID = nbt.TagEnd
	}
	root := nbt.NewCompound().Set("block_entities", nbt.List{
		ElemID: elemID,
		Elems:  elems,
	})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644)
}

// ChunkBeaconBlockEntitiesNBT returns all beacon block entity NBT compounds
// located in chunk (cx, cz) of dimension for Anvil chunk serialization.
func (s *Server) ChunkBeaconBlockEntitiesNBT(dimension string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	dim := world.NormalizeDimension(dimension)
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	var out []*nbt.Compound
	for k, b := range bs.beacons {
		if b == nil || k.dim != dim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			out = append(out, EncodeBeaconBlockEntityNBT(*b))
		}
	}
	bs.mu.Unlock()
	return out
}

// UnloadChunkBeacons removes all beacon block entities in chunk (cx, cz) of
// dimension from runtime memory and returns their serialized NBT compounds.
func (s *Server) UnloadChunkBeacons(dimension string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	dim := world.NormalizeDimension(dimension)
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	var out []*nbt.Compound
	for k, b := range bs.beacons {
		if k.dim != dim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			if b != nil {
				out = append(out, EncodeBeaconBlockEntityNBT(*b))
			}
			delete(bs.beacons, k)
			bs.entriesGen++
		}
	}
	bs.mu.Unlock()
	return out
}

// LoadChunkBeaconBlockEntitiesNBT restores any minecraft:beacon block entities
// from a chunk's `block_entities` NBT list.
func (s *Server) LoadChunkBeaconBlockEntitiesNBT(dimension string, list nbt.List) {
	if s == nil {
		return
	}
	dim := world.NormalizeDimension(dimension)
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok {
			continue
		}
		if b, ok := DecodeBeaconBlockEntityNBT(comp); ok {
			b.Dimension = dim
			cp := b.Clone()
			bs.beacons[beaconKey{dim: dim, x: cp.X, y: cp.Y, z: cp.Z}] = &cp
			bs.entriesGen++
		}
	}
	bs.mu.Unlock()
}

// --- Beacon Container UI (Open / Click / SetBeaconPacket / Sync) ---

// OpenBeacon opens the beacon UI at (x, y, z) in session's dimension and sends
// open_screen (MenuTypeBeacon = 9), container_set_content (37 slots), and the
// three container_set_data properties (levels, primary effect, secondary effect).
func (s *Server) OpenBeacon(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	dim := session.Dimension()
	if dim == "" {
		dim = world.DimensionOverworld
	}
	b, _ := s.UpdateBeaconAtInDim(dim, x, y, z, session)
	if !canSessionUnlockBeacon(session, b) {
		s.playBeaconSound(dim, x, y, z, "minecraft:block.chest.locked")
		return 0, nil
	}
	title := "Beacon"
	if b.CustomName != "" {
		title = b.CustomName
	}

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    MenuTypeBeacon,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	carried := tr.carried
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, MenuTypeBeacon, title)); err != nil {
			return cid, err
		}
		slots := s.buildBeaconMenuSlots(session, world.ItemStack{})
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
			return cid, err
		}
		if err := s.sendBeaconDataProperties(session, cid, dim, x, y, z); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

func (s *Server) buildBeaconMenuSlots(session *PlayerSession, paymentSlot world.ItemStack) []world.ItemStack {
	inv := session.Inventory()
	slots := make([]world.ItemStack, BeaconMenuSlotCount)
	slots[BeaconSlotPayment] = paymentSlot
	copy(slots[1:28], inv[9:36])
	copy(slots[28:37], inv[36:45])
	return slots
}

func (s *Server) sendBeaconDataProperties(session *PlayerSession, containerID int32, dim string, x, y, z int) error {
	if session == nil || session.send == nil {
		return nil
	}
	b, _ := s.BeaconAtInDim(dim, x, y, z)
	if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, BeaconDataLevels, int16(b.Levels))); err != nil {
		return err
	}
	if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, BeaconDataPrimaryEffect, EncodeBeaconMenuEffectData(b.PrimaryEffect))); err != nil {
		return err
	}
	return session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, BeaconDataSecondaryEffect, EncodeBeaconMenuEffectData(b.SecondaryEffect)))
}

// HandleBeaconClick processes a ContainerClick on an open BeaconMenu screen,
// enforcing the 1-item payment slot filter (`#minecraft:beacon_payment_items`)
// on slot 0 and syncing slot state.
func (s *Server) HandleBeaconClick(session *PlayerSession, click ContainerClick) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.ContainerID != click.ContainerID || tr.open.MenuType != MenuTypeBeacon {
		tr.mu.Unlock()
		return nil
	}
	slot := int(click.Slot)

	if slot == -999 {
		if !tr.carried.IsEmpty() {
			dropCount := tr.carried.Count
			if click.Button == 1 {
				dropCount = 1
			}
			dropStack := world.NewItemStack(tr.carried.ResolvedItemID(), dropCount)
			rem := tr.carried.Count - dropCount
			if rem <= 0 {
				tr.carried = world.ItemStack{}
			} else {
				tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			s.SpawnItemEntity(snap.X, snap.Y+0.5, snap.Z, dropStack)
		}
		tr.mu.Unlock()
		return s.syncOpenBeacon(session)
	}

	s.applyBeaconClickLocked(session, tr, slot, click.Button, click.Mode)
	tr.mu.Unlock()
	return s.syncOpenBeacon(session)
}

func (s *Server) applyBeaconClickLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	slot int,
	button int8,
	mode int32,
) {
	if slot < 0 || slot >= BeaconMenuSlotCount || tr.open == nil {
		return
	}
	// tr.open.Crafting[0] stores the transient 1-item payment slot so
	// CloseContainer automatically returns unconsumed payment items on close.
	slots := s.buildBeaconMenuSlots(session, tr.open.Crafting[0])

	switch mode {
	case ContainerInputPickup:
		if slot == BeaconSlotPayment {
			// Payment slot max count = 1, only beacon payment items allowed.
			if tr.carried.IsEmpty() {
				if !slots[0].IsEmpty() {
					tr.carried = slots[0]
					slots[0] = world.ItemStack{}
				}
			} else if IsBeaconPaymentItem(tr.carried) {
				if slots[0].IsEmpty() {
					slots[0] = world.NewItemStack(tr.carried.ResolvedItemID(), 1)
					rem := tr.carried.Count - 1
					if rem <= 0 {
						tr.carried = world.ItemStack{}
					} else {
						tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), rem)
					}
				} else if tr.carried.Count == 1 {
					slots[0], tr.carried = tr.carried, slots[0]
				}
			}
		} else {
			slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
		}

	case ContainerInputQuickMove:
		if slot == BeaconSlotPayment {
			if !slots[0].IsEmpty() {
				slots[0] = mergeIntoSlotSlice(slots, slots[0], 1, BeaconMenuSlotCount)
			}
		} else {
			clicked := slots[slot]
			if !clicked.IsEmpty() {
				if slots[0].IsEmpty() && IsBeaconPaymentItem(clicked) && clicked.Count >= 1 {
					slots[0] = world.NewItemStack(clicked.ResolvedItemID(), 1)
					rem := clicked.Count - 1
					if rem <= 0 {
						slots[slot] = world.ItemStack{}
					} else {
						slots[slot] = world.NewItemStack(clicked.ResolvedItemID(), rem)
					}
				} else if slot >= 1 && slot < 28 {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 28, BeaconMenuSlotCount)
				} else if slot >= 28 && slot < BeaconMenuSlotCount {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 1, 28)
				}
			}
		}

	case ContainerInputSwap:
		if button >= 0 && button < 9 && slot != BeaconSlotPayment {
			hotbarIdx := 28 + int(button)
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
		} else if button == 40 && slot != BeaconSlotPayment {
			offStack := session.InventorySlot(OffHandContainerSlot)
			slots[slot], offStack = offStack, slots[slot]
			session.SetInventorySlot(OffHandContainerSlot, offStack)
		}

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
			s.SpawnItemEntity(snap.X, snap.Y+0.5, snap.Z, dropStack)
		}

	case ContainerInputPickupAll:
		applyPickupAllSlice(slots, &tr.carried, 0)
	}

	tr.open.Crafting[0] = slots[BeaconSlotPayment]
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[1+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[28+i])
	}
}

// HandleSetBeaconPacket processes a ServerboundSetBeaconPacket (0x34) from
// session while a BeaconMenu is open: validates that a payment item is present
// in slot 0 and that the requested primary/secondary effects are valid for the
// beacon's pyramid level, consumes 1 payment item, updates the beacon's effects,
// plays "minecraft:block.beacon.power_select", applies effects immediately, and
// syncs the container.
func (s *Server) HandleSetBeaconPacket(session *PlayerSession, primaryEffectID, secondaryEffectID string) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.MenuType != MenuTypeBeacon {
		tr.mu.Unlock()
		return nil
	}
	bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
	payment := tr.open.Crafting[0]
	if payment.IsEmpty() || !IsBeaconPaymentItem(payment) {
		tr.mu.Unlock()
		return nil
	}
	tr.mu.Unlock()

	dim := session.Dimension()
	if dim == "" {
		dim = world.DimensionOverworld
	}
	normDim := world.NormalizeDimension(dim)

	b, _ := s.UpdateBeaconAtInDim(normDim, bx, by, bz, session)
	if b.Levels <= 0 {
		return nil
	}

	prim := ""
	if primaryEffectID != "" {
		prim = canonicalEffectID(primaryEffectID)
		if !IsValidBeaconPrimaryEffect(b.Levels, prim) {
			return nil
		}
	}
	sec := ""
	if secondaryEffectID != "" {
		sec = canonicalEffectID(secondaryEffectID)
		if !IsValidBeaconSecondaryEffect(b.Levels, prim, sec) {
			return nil
		}
	}

	// Consume 1 item from payment slot 0.
	tr.mu.Lock()
	if tr.open == nil || tr.open.MenuType != MenuTypeBeacon {
		tr.mu.Unlock()
		return nil
	}
	curPay := tr.open.Crafting[0]
	if curPay.IsEmpty() || !IsBeaconPaymentItem(curPay) {
		tr.mu.Unlock()
		return nil
	}
	rem := curPay.Count - 1
	if rem <= 0 {
		tr.open.Crafting[0] = world.ItemStack{}
	} else {
		tr.open.Crafting[0] = world.NewItemStack(curPay.ResolvedItemID(), rem)
	}
	tr.mu.Unlock()

	bs := s.beaconState()
	bs.mu.Lock()
	be := s.getOrCreateBeaconLocked(bs, normDim, bx, by, bz)
	be.PrimaryEffect = prim
	be.SecondaryEffect = sec
	be.LastBuilder = session
	bs.mu.Unlock()

	_ = s.SaveBeacons()
	s.playBeaconSound(normDim, bx, by, bz, SoundBeaconPowerSelect)
	s.ApplyBeaconEffectsAtInDim(normDim, bx, by, bz)
	s.broadcastBeaconDataToViewers(normDim, bx, by, bz)
	s.BroadcastBeaconBlockEntityData(normDim, bx, by, bz)
	return s.syncOpenBeacon(session)
}

// HandleSetBeaconRawPacket decodes a ServerboundSetBeaconPacket (`0x34`) from
// `r` and dispatches it to `HandleSetBeaconPacket(session, primaryID, secondaryID)`.
func (s *Server) HandleSetBeaconRawPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || r == nil {
		return nil
	}
	primaryID, secondaryID, err := DecodeSetBeaconPacket(r)
	if err != nil {
		return err
	}
	return s.HandleSetBeaconPacket(session, primaryID, secondaryID)
}

// BroadcastBeaconBlockEntityData broadcasts ClientboundBlockEntityDataPacket
// (`0x06`, `BlockEntityTypeBeacon = 15`) for the beacon at (dim, x, y, z).
func (s *Server) BroadcastBeaconBlockEntityData(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	s.syncShowcaseChunkInMemory(normDim, x, z)
	be, ok := s.BeaconAtInDim(normDim, x, y, z)
	if !ok {
		return
	}
	pkt := EncodeBlockEntityDataPacket(x, y, z, BlockEntityTypeBeacon, be.ToUpdateTagNBT())
	s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlayBlockEntityDataCB, pkt)
}

func (s *Server) syncOpenBeacon(session *PlayerSession) error {
	if s == nil || session == nil || session.send == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.MenuType != MenuTypeBeacon {
		tr.mu.Unlock()
		return nil
	}
	cid := tr.open.ContainerID
	bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
	pay := tr.open.Crafting[0]
	carried := tr.carried
	tr.mu.Unlock()

	dim := session.Dimension()
	if dim == "" {
		dim = world.DimensionOverworld
	}
	slots := s.buildBeaconMenuSlots(session, pay)
	stateID := session.NextContainerStateID()
	if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
		return err
	}
	return s.sendBeaconDataProperties(session, cid, dim, bx, by, bz)
}

func (s *Server) broadcastBeaconDataToViewers(dim string, bx, by, bz int) {
	normDim := world.NormalizeDimension(dim)
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		if sess == nil || world.NormalizeDimension(sess.Dimension()) != normDim {
			continue
		}
		open := sess.OpenContainer()
		if open == nil || open.MenuType != MenuTypeBeacon ||
			open.BlockX != bx || open.BlockY != by || open.BlockZ != bz {
			continue
		}
		_ = s.sendBeaconDataProperties(sess, open.ContainerID, normDim, bx, by, bz)
	}
}

func canSessionUnlockBeacon(session *PlayerSession, b BeaconBlockEntity) bool {
	if b.Lock == "" && b.LockTag == nil {
		return true
	}
	if session == nil {
		return false
	}
	if session.Snapshot().GameMode == GameModeSpectator {
		return true
	}
	held := session.HeldItem()
	if held.IsEmpty() {
		return false
	}
	heldMeta := session.HeldItemMeta()
	if lc, ok := b.LockTag.(*nbt.Compound); ok && lc != nil {
		if reqItems, hasItems := nbtStringTag(lc, "items"); hasItems && reqItems != "" {
			if canonicalBeaconResource(held.ResolvedID()) != canonicalBeaconResource(reqItems) {
				return false
			}
		}
		if comps, hasComps := nbtCompoundTag(lc, "components"); hasComps && comps != nil {
			if cn, hasCN := comps.Get("minecraft:custom_name"); hasCN {
				if heldMeta.CustomName != decodeChatComponentTagCompat(cn).PlainText() {
					return false
				}
			}
		}
		return true
	}
	return b.Lock != "" && heldMeta.CustomName == b.Lock
}
