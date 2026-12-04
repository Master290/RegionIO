// Dispenser and dropper Anvil (.mca) chunk block-entity persistence,
// SaveDispensers/LoadDispensers, and NBT encoding/decoding helpers.

package server

import (
	"os"
	"path/filepath"
	"sort"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// --- Persistence: Anvil (.mca) block_entities + SaveDispensers & LoadDispensers ---

func (s *Server) dispensersFilePath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "dispensers.nbt")
}

func (s *Server) scanLoadedChunkDispenserBlocksLocked(ds *serverDispenserState, dim string, cx, cz int32) {
	cache := s.DimensionChunks(dim)
	if cache == nil || !cache.IsChunkLoaded(cx, cz) {
		return
	}
	for _, entry := range cache.LoadedChunkMatchingBlocks(cx, cz, IsDispenserOrDropperBlock) {
		wx, y, wz, st := entry[0], entry[1], entry[2], uint16(entry[3])
		key := dispenserBlockKey{dim: dim, x: wx, y: y, z: wz}
		isDrop := world.BlockName(st) == "minecraft:dropper"
		if existing, exists := ds.blocks[key]; !exists || existing == nil {
			ds.blocks[key] = &DispenserBlockEntity{
				Dimension: dim,
				X:         wx,
				Y:         y,
				Z:         wz,
				IsDropper: isDrop,
			}
		} else {
			existing.IsDropper = isDrop
		}
	}
}

// SaveChunkDispensers persists all `minecraft:dispenser` and `minecraft:dropper`
// block entities in chunk (cx, cz) of dim to the chunk's Anvil `block_entities` list.
func (s *Server) SaveChunkDispensers(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := normalizeDispenserDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	comps := s.ChunkDispenserBlockEntitiesNBT(normDim, cx, cz)
	return cache.SaveChunkBlockEntities(cx, cz, IsDispenserOrDropperBlockEntityID, comps)
}

// SaveDispensersToStore flushes all tracked dispensers and droppers across all
// dimensions into their chunks' Anvil (.mca) `block_entities` lists.
func (s *Server) SaveDispensersToStore() error {
	if s == nil {
		return nil
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureDispensersLoadedLocked(ds)
	chunks := make(map[storageChunkKey]struct{})
	for ck := range ds.loadedChunk {
		chunks[ck] = struct{}{}
	}
	for k := range ds.blocks {
		chunks[storageChunkKey{dim: k.dim, cx: int32(k.x >> 4), cz: int32(k.z >> 4)}] = struct{}{}
	}
	ds.mu.Unlock()

	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		if cache := s.loadedDimensionCache(dim); cache != nil {
			for _, coord := range cache.LoadedChunkCoords() {
				ck := storageChunkKey{dim: dim, cx: coord[0], cz: coord[1]}
				if _, ok := chunks[ck]; ok {
					continue
				}
				if len(cache.LoadedChunkMatchingBlocks(coord[0], coord[1], IsDispenserOrDropperBlock)) > 0 {
					chunks[ck] = struct{}{}
				}
			}
		}
	}

	var firstErr error
	for ck := range chunks {
		if err := s.SaveChunkDispensers(ck.dim, ck.cx, ck.cz); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// SaveDispensers persists all dispensers and droppers into Anvil (.mca) chunk
// `block_entities` AND (if WorldDir is configured) `<WorldDir>/dispensers.nbt`.
func (s *Server) SaveDispensers() error {
	if s == nil {
		return nil
	}
	storeErr := s.SaveDispensersToStore()
	path := s.dispensersFilePath()
	if path == "" {
		return storeErr
	}
	root := s.SaveDispensersToNBT()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644); err != nil {
		return err
	}
	return storeErr
}

// LoadDispensers loads all persisted dispensers and droppers from the Anvil
// (.mca) store and (if present) `<WorldDir>/dispensers.nbt`.
func (s *Server) LoadDispensers() error {
	if s == nil {
		return nil
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	ds.loadedStore = false
	s.ensureDispensersLoadedLocked(ds)
	var storeLoaded []*DispenserBlockEntity
	for _, be := range ds.blocks {
		if be != nil {
			storeLoaded = append(storeLoaded, be.Clone())
		}
	}
	ds.mu.Unlock()
	for _, be := range storeLoaded {
		s.BindNoteBlockAndJukeboxRedstone(be.Dimension)
		if be.LootTable == "" {
			s.updateDispenserComparatorsAndBroadcast(be.Dimension, be.X, be.Y, be.Z)
		}
	}

	path := s.dispensersFilePath()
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
	root, ok := parsedTag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}
	s.LoadDispensersFromNBT(root)
	return nil
}

// SaveDispensersToNBT serializes all dispensers and droppers into an NBT compound.
func (s *Server) SaveDispensersToNBT() *nbt.Compound {
	root := nbt.NewCompound()
	if s == nil {
		return root
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureDispensersLoadedLocked(ds)
	keys := make([]dispenserBlockKey, 0, len(ds.blocks))
	for k := range ds.blocks {
		keys = append(keys, k)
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

	var entries []nbt.Tag
	for _, k := range keys {
		be := ds.blocks[k]
		if be == nil {
			continue
		}
		c := EncodeDispenserBlockEntityNBT(be)
		c.Set("Dimension", nbt.String(normalizeDispenserDim(be.Dimension)))
		entries = append(entries, c)
	}
	ds.mu.Unlock()

	root.Set("Dispensers", nbt.List{ElemID: nbt.TagCompound, Elems: entries})
	return root
}

func encodeDispenserSlotComponents(be *DispenserBlockEntity, slotIdx int) *nbt.Compound {
	if be == nil || slotIdx < 0 || slotIdx >= DispenserSlotCount {
		return nil
	}
	st := be.Slots[slotIdx]
	var shulkerArr *[ChestSlotCount]world.ItemStack
	var shData *ShulkerBoxItemData
	if IsShulkerBoxItemOrBlock(st.ResolvedID()) {
		if be.SlotShulkerData[slotIdx] != nil && !be.SlotShulkerData[slotIdx].IsEmpty() {
			shData = be.SlotShulkerData[slotIdx]
		} else {
			for i := 0; i < ChestSlotCount; i++ {
				if !be.SlotShulkerItems[slotIdx][i].IsEmpty() {
					cp := be.SlotShulkerItems[slotIdx]
					shulkerArr = &cp
					break
				}
			}
		}
	}
	comp := encodeHopperItemComponents(be.SlotComponents[slotIdx], be.SlotMeta[slotIdx], be.SlotPotions[slotIdx], shulkerArr)
	if shData != nil {
		if shComp := EncodeShulkerBoxItemComponentsNBT(shData); shComp != nil {
			if comp == nil {
				comp = shComp
			} else {
				for _, k := range shComp.Keys() {
					if v, ok := shComp.Get(k); ok {
						comp.Set(k, world.CloneNBTTag(v))
					}
				}
			}
		}
	}
	fw := be.SlotFireworks[slotIdx]
	if fw.FlightDuration > 0 || len(fw.Explosions) > 0 {
		if comp == nil {
			comp = nbt.NewCompound()
		}
		comp.Set("minecraft:fireworks", WriteFireworksNBT(fw))
	}
	if comp != nil && comp.Len() == 0 {
		return nil
	}
	return comp
}

// EncodeDispenserBlockEntityNBT serializes a DispenserBlockEntity (dispenser or
// dropper) into a vanilla 26.1.2 `block_entities` NBT compound (`id`, `x`, `y`,
// `z`, `keepPacked`, optional `CustomName` / `lock`, and either
// `LootTable`/`LootTableSeed` or `Items` with 26.1.2 `components`).
func EncodeDispenserBlockEntityNBT(be *DispenserBlockEntity) *nbt.Compound {
	c := nbt.NewCompound()
	if be == nil {
		return c
	}
	id := "minecraft:dispenser"
	if be.IsDropper {
		id = "minecraft:dropper"
	}
	c.Set("id", nbt.String(id))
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
		c.Set("LootTable", nbt.String(canonicalResourceName(be.LootTable)))
		if be.LootTableSeed != 0 {
			c.Set("LootTableSeed", nbt.Long(be.LootTableSeed))
		}
	} else {
		var itemTags []nbt.Tag
		for slotIdx := 0; slotIdx < DispenserSlotCount; slotIdx++ {
			st := be.Slots[slotIdx]
			if st.IsEmpty() || st.Count <= 0 {
				continue
			}
			it := nbt.NewCompound()
			it.Set("Slot", nbt.Byte(int8(slotIdx)))
			it.Set("id", nbt.String(st.ResolvedID()))
			it.Set("count", nbt.Int(st.Count))
			if comp := encodeDispenserSlotComponents(be, slotIdx); comp != nil {
				it.Set("components", comp)
			}
			itemTags = append(itemTags, it)
		}
		elemID := byte(nbt.TagEnd)
		if len(itemTags) > 0 {
			elemID = nbt.TagCompound
		}
		c.Set("Items", nbt.List{ElemID: elemID, Elems: itemTags})
	}
	return c
}

// DecodeDispenserBlockEntityNBT deserializes a DispenserBlockEntity (dispenser
// or dropper) from a vanilla 26.1.2 `block_entities` NBT compound (or legacy sidecar).
func DecodeDispenserBlockEntityNBT(c *nbt.Compound, fallbackDim string) (*DispenserBlockEntity, bool) {
	if c == nil {
		return nil, false
	}
	idStr, _ := nbtGetString(c, "id")
	normID := canonicalResourceName(idStr)
	if idStr != "" && normID != "minecraft:dispenser" && normID != "minecraft:dropper" {
		return nil, false
	}
	dim, _ := nbtGetString(c, "Dimension")
	if dim == "" {
		dim = fallbackDim
	}
	normDim := normalizeDispenserDim(dim)
	x, okX := nbtGetInt(c, "x")
	y, okY := nbtGetInt(c, "y")
	z, okZ := nbtGetInt(c, "z")
	if !okX || !okY || !okZ {
		return nil, false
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
	if lootTable != "" {
		lootTable = canonicalResourceName(lootTable)
	}
	var lootTableSeed int64
	if rawSeed, ok := c.Get("LootTableSeed"); ok {
		switch sv := rawSeed.(type) {
		case nbt.Long:
			lootTableSeed = int64(sv)
		case nbt.Int:
			lootTableSeed = int64(sv)
		}
	}

	be := &DispenserBlockEntity{
		Dimension:     normDim,
		X:             int(x),
		Y:             int(y),
		Z:             int(z),
		IsDropper:     normID == "minecraft:dropper",
		CustomName:    customName,
		CustomNameTag: customNameTag,
		Lock:          lockStr,
		LockTag:       lockTag,
		LootTable:     lootTable,
		LootTableSeed: lootTableSeed,
	}
	if lootTable == "" {
		if itemElems, ok := nbtGetListElems(c, "Items"); ok {
			for _, itElem := range itemElems {
				itComp, ok := itElem.(*nbt.Compound)
				if !ok || itComp == nil {
					continue
				}
				slotByte, okSlot := nbtGetByte(itComp, "Slot")
				slotIdx := int(slotByte)
				if !okSlot || slotIdx < 0 || slotIdx >= DispenserSlotCount {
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
				be.Slots[slotIdx] = world.NewNamedItemStack(itemID, count)

				rawComp, meta, pot, shArr := decodeHopperItemComponents(itComp)
				if pot == "" {
					if legacyPot, ok := nbtGetString(itComp, "Potion"); ok && legacyPot != "" {
						pot = legacyPot
					}
				}
				if pot != "" {
					pot = canonicalResourceName(pot)
				}
				if meta.IsEmpty() {
					meta = decodeItemMetaFromNBT(itComp)
					if meta.Damage == 0 {
						if dmg, ok := nbtGetInt(itComp, "Damage"); ok && dmg > 0 {
							meta.Damage = dmg
						}
					}
					if meta.CustomName == "" {
						if cname, ok := nbtGetString(itComp, "CustomName"); ok && cname != "" {
							meta.CustomName = cname
						}
					}
				}
				be.SlotComponents[slotIdx] = rawComp
				be.SlotMeta[slotIdx] = meta
				be.SlotPotions[slotIdx] = pot
				if rawComp != nil {
					if IsShulkerBoxItemOrBlock(itemID) {
						if shData, hasSh := DecodeShulkerBoxItemComponentsNBT(rawComp); hasSh && shData != nil {
							be.SlotShulkerData[slotIdx] = shData
							be.SlotShulkerItems[slotIdx] = shData.Slots
						} else if shArr != nil {
							be.SlotShulkerItems[slotIdx] = *shArr
						}
					}
					if rawFW, hasFW := rawComp.Get("minecraft:fireworks"); hasFW {
						if fwComp, isComp := rawFW.(*nbt.Compound); isComp {
							if fw, valid := ReadFireworksNBT(fwComp); valid {
								be.SlotFireworks[slotIdx] = fw
							}
						}
					}
				} else if shArr != nil {
					be.SlotShulkerItems[slotIdx] = *shArr
				}
			}
		}
	}
	return be, true
}

func nbtGetString(c *nbt.Compound, key string) (string, bool) {
	if c == nil {
		return "", false
	}
	if t, ok := c.Get(key); ok {
		if s, ok := t.(nbt.String); ok {
			return string(s), true
		}
	}
	return "", false
}

func nbtGetInt(c *nbt.Compound, key string) (int32, bool) {
	if c == nil {
		return 0, false
	}
	if t, ok := c.Get(key); ok {
		switch v := t.(type) {
		case nbt.Int:
			return int32(v), true
		case nbt.Short:
			return int32(v), true
		case nbt.Byte:
			return int32(v), true
		}
	}
	return 0, false
}

func nbtGetByte(c *nbt.Compound, key string) (int8, bool) {
	if c == nil {
		return 0, false
	}
	if t, ok := c.Get(key); ok {
		if b, ok := t.(nbt.Byte); ok {
			return int8(b), true
		}
	}
	return 0, false
}

func nbtGetListElems(c *nbt.Compound, key string) ([]nbt.Tag, bool) {
	if c == nil {
		return nil, false
	}
	t, ok := c.Get(key)
	if !ok {
		return nil, false
	}
	switch v := t.(type) {
	case nbt.List:
		return v.Elems, true
	case *nbt.List:
		if v != nil {
			return v.Elems, true
		}
	}
	return nil, false
}

// LoadDispensersFromNBT restores dispensers and droppers from an NBT compound.
func (s *Server) LoadDispensersFromNBT(root *nbt.Compound) int {
	if s == nil || root == nil {
		return 0
	}
	listElems, ok := nbtGetListElems(root, "Dispensers")
	if !ok {
		return 0
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	loaded := 0
	var dimsToBind []string
	for _, elem := range listElems {
		c, ok := elem.(*nbt.Compound)
		if !ok || c == nil {
			continue
		}
		be, ok := DecodeDispenserBlockEntityNBT(c, world.DimensionOverworld)
		if !ok || be == nil {
			continue
		}
		ds.blocks[dispenserBlockKey{dim: be.Dimension, x: be.X, y: be.Y, z: be.Z}] = be
		ds.loadedChunk[storageChunkKey{dim: be.Dimension, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}] = true
		dimsToBind = append(dimsToBind, be.Dimension)
		loaded++
	}
	ds.mu.Unlock()

	for _, d := range dimsToBind {
		s.BindNoteBlockAndJukeboxRedstone(d)
	}
	return loaded
}

// ChunkDispenserBlockEntitiesNBT returns vanilla `block_entities` NBT compounds
// for all dispensers and droppers in chunk (cx, cz) of dim.
func (s *Server) ChunkDispenserBlockEntitiesNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := normalizeDispenserDim(dim)
	cache := s.DimensionChunks(normDim)
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, cx, cz)
	s.scanLoadedChunkDispenserBlocksLocked(ds, normDim, cx, cz)

	var keys []dispenserBlockKey
	for k, be := range ds.blocks {
		if k.dim != normDim || be == nil {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			if cache != nil && cache.IsChunkLoaded(cx, cz) {
				if !IsDispenserOrDropperBlock(cache.GetBlock(k.x, k.y, k.z)) {
					continue
				}
			}
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].y != keys[j].y {
			return keys[i].y < keys[j].y
		}
		if keys[i].z != keys[j].z {
			return keys[i].z < keys[j].z
		}
		return keys[i].x < keys[j].x
	})
	var out []*nbt.Compound
	for _, k := range keys {
		if be := ds.blocks[k]; be != nil {
			out = append(out, EncodeDispenserBlockEntityNBT(be))
		}
	}
	ds.mu.Unlock()
	return out
}

// UnloadChunkDispensers removes all dispensers and droppers in chunk (cx, cz)
// of dim from runtime memory and returns their serialized NBT compounds.
func (s *Server) UnloadChunkDispensers(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := normalizeDispenserDim(dim)
	comps := s.ChunkDispenserBlockEntitiesNBT(normDim, cx, cz)
	if cache := s.DimensionChunks(normDim); cache != nil {
		_ = cache.SaveChunkBlockEntities(cx, cz, IsDispenserOrDropperBlockEntityID, comps)
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	for k := range ds.blocks {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			delete(ds.blocks, k)
		}
	}
	ds.loadedChunk[storageChunkKey{dim: normDim, cx: cx, cz: cz}] = true
	ds.mu.Unlock()
	return comps
}

// LoadChunkDispenserBlockEntitiesNBT loads dispenser and dropper block entities
// from a chunk's `block_entities` NBT list.
func (s *Server) LoadChunkDispenserBlockEntitiesNBT(dim string, list []*nbt.Compound) int {
	if s == nil || len(list) == 0 {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	loaded := 0
	chunks := make(map[storageChunkKey]struct{})
	for _, c := range list {
		be, ok := DecodeDispenserBlockEntityNBT(c, normDim)
		if !ok || be == nil {
			continue
		}
		ck := storageChunkKey{dim: be.Dimension, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}
		ds.loadedChunk[ck] = true
		chunks[ck] = struct{}{}
		ds.blocks[dispenserBlockKey{dim: be.Dimension, x: be.X, y: be.Y, z: be.Z}] = be
		loaded++
	}
	ds.mu.Unlock()
	for ck := range chunks {
		_ = s.SaveChunkDispensers(ck.dim, ck.cx, ck.cz)
	}
	if loaded > 0 {
		s.BindNoteBlockAndJukeboxRedstone(normDim)
	}
	return loaded
}
