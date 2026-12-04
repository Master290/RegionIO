package server

import (
	"os"
	"path/filepath"
	"sort"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// EncodeBrewingStandBlockEntityNBT serializes b into a vanilla 26.1.2
// brewing_stand block entity NBT compound.
func EncodeBrewingStandBlockEntityNBT(b BrewingStandBlockEntity) *nbt.Compound {
	b = b.Clone()
	c := nbt.NewCompound().
		Set("id", nbt.String("minecraft:brewing_stand")).
		Set("x", nbt.Int(b.X)).
		Set("y", nbt.Int(b.Y)).
		Set("z", nbt.Int(b.Z)).
		Set("keepPacked", nbt.Byte(0)).
		Set("BrewTime", nbt.Short(b.BrewTime)).
		Set("Fuel", nbt.Byte(int8(b.Fuel)))
	if b.CustomNameTag != nil && (b.CustomName == "" || world.ExtractCustomNameFromNBTTag(b.CustomNameTag) == b.CustomName) {
		c.Set("CustomName", world.CloneNBTTag(b.CustomNameTag))
	} else if b.CustomName != "" {
		c.Set("CustomName", nbt.String(b.CustomName))
	}
	if b.LockTag != nil && (b.Lock == "" || world.ExtractLockStringFromNBTTag(b.LockTag) == b.Lock) {
		c.Set("lock", world.CloneNBTTag(b.LockTag))
	} else if b.Lock != "" {
		c.Set("lock", nbt.String(b.Lock))
	}

	var items []nbt.Tag
	for slot, st := range b.Items {
		if st.IsEmpty() {
			continue
		}
		itemID := st.ResolvedID()
		if itemID == "" || itemID == "minecraft:air" {
			continue
		}
		itemComp := nbt.NewCompound().
			Set("Slot", nbt.Byte(slot)).
			Set("id", nbt.String(itemID)).
			Set("count", nbt.Int(st.Count))
		var comps *nbt.Compound
		if b.SlotComponents[slot] != nil && b.SlotComponents[slot].Len() > 0 {
			comps = world.CloneNBTCompound(b.SlotComponents[slot])
		}
		if slot < 3 && IsPotionItem(st) {
			pType := b.PotionTypes[slot]
			if pType == "" {
				pType = PotionWater
			}
			if comps == nil {
				comps = nbt.NewCompound()
			}
			var pcComp *nbt.Compound
			if existingPC, ok := comps.Get("minecraft:potion_contents"); ok {
				if existingMap, ok := existingPC.(*nbt.Compound); ok {
					pcComp = world.CloneNBTCompound(existingMap)
				}
			}
			if pcComp == nil {
				pcComp = nbt.NewCompound()
			}
			pcComp.Set("potion", nbt.String(canonicalPotionID(pType)))
			comps.Set("minecraft:potion_contents", pcComp)
		}
		if comps != nil && comps.Len() > 0 {
			itemComp.Set("components", comps)
		}
		items = append(items, itemComp)
	}
	c.Set("Items", nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  items,
	})
	return c
}

// DecodeBrewingStandBlockEntityNBT parses a vanilla 26.1.2 brewing_stand block
// entity NBT compound.
func DecodeBrewingStandBlockEntityNBT(c *nbt.Compound) (BrewingStandBlockEntity, bool) {
	if c == nil {
		return BrewingStandBlockEntity{}, false
	}
	idTag, ok := c.Get("id")
	if !ok {
		return BrewingStandBlockEntity{}, false
	}
	idStr, ok := idTag.(nbt.String)
	if !ok || normalizeBrewingItem(string(idStr)) != "minecraft:brewing_stand" {
		return BrewingStandBlockEntity{}, false
	}

	b := BrewingStandBlockEntity{
		ID:        "minecraft:brewing_stand",
		Dimension: world.DimensionOverworld,
	}
	if dimTag, ok := c.Get("dimension"); ok {
		if ds, ok := dimTag.(nbt.String); ok && string(ds) != "" {
			b.Dimension = world.NormalizeDimension(string(ds))
		}
	}
	if cnTag, ok := c.Get("CustomName"); ok {
		b.CustomNameTag = world.CloneNBTTag(cnTag)
		b.CustomName = world.ExtractCustomNameFromNBTTag(cnTag)
	}
	if lockTag, ok := c.Get("lock"); ok {
		b.LockTag = world.CloneNBTTag(lockTag)
		b.Lock = world.ExtractLockStringFromNBTTag(lockTag)
	} else if lockTag, ok := c.Get("Lock"); ok {
		b.LockTag = world.CloneNBTTag(lockTag)
		b.Lock = world.ExtractLockStringFromNBTTag(lockTag)
	}
	if xTag, ok := c.Get("x"); ok {
		if v, ok := xTag.(nbt.Int); ok {
			b.X = int(v)
		}
	}
	if yTag, ok := c.Get("y"); ok {
		if v, ok := yTag.(nbt.Int); ok {
			b.Y = int(v)
		}
	}
	if zTag, ok := c.Get("z"); ok {
		if v, ok := zTag.(nbt.Int); ok {
			b.Z = int(v)
		}
	}
	if btTag, ok := c.Get("BrewTime"); ok {
		switch v := btTag.(type) {
		case nbt.Short:
			b.BrewTime = int16(v)
		case nbt.Int:
			b.BrewTime = int16(v)
		}
	}
	if fuelTag, ok := c.Get("Fuel"); ok {
		switch v := fuelTag.(type) {
		case nbt.Byte:
			b.Fuel = int16(int8(v))
		case nbt.Short:
			b.Fuel = int16(v)
		case nbt.Int:
			b.Fuel = int16(v)
		}
	}

	if itemsTag, ok := c.Get("Items"); ok {
		var listElems []nbt.Tag
		switch v := itemsTag.(type) {
		case nbt.List:
			listElems = v.Elems
		case *nbt.List:
			if v != nil {
				listElems = v.Elems
			}
		}
		for _, elem := range listElems {
			ic, ok := elem.(*nbt.Compound)
			if !ok {
				continue
			}
			slotTag, hasSlot := ic.Get("Slot")
			idTag, hasID := ic.Get("id")
			if !hasSlot || !hasID {
				continue
			}
			slotByte, ok1 := slotTag.(nbt.Byte)
			itemName, ok2 := idTag.(nbt.String)
			if !ok1 || !ok2 {
				continue
			}
			slot := int(uint8(slotByte))
			if slot < 0 || slot >= BrewingStandSlotCount {
				continue
			}
			count := int32(1)
			if ct, ok := ic.Get("count"); ok {
				switch v := ct.(type) {
				case nbt.Int:
					count = int32(v)
				case nbt.Byte:
					count = int32(v)
				}
			} else if ct, ok := ic.Get("Count"); ok {
				if v, ok := ct.(nbt.Byte); ok {
					count = int32(v)
				}
			}
			if count <= 0 {
				continue
			}
			st := world.NewNamedItemStack(string(itemName), count)
			if st.IsEmpty() {
				continue
			}
			b.Items[slot] = st
			if compTag, ok := ic.Get("components"); ok {
				if comp, ok := compTag.(*nbt.Compound); ok && comp.Len() > 0 {
					b.SlotComponents[slot] = world.CloneNBTCompound(comp)
				}
			}
			if slot < 3 && IsPotionItem(st) {
				pType := ""
				if b.SlotComponents[slot] != nil {
					if pcTag, ok := b.SlotComponents[slot].Get("minecraft:potion_contents"); ok {
						switch pc := pcTag.(type) {
						case nbt.String:
							if string(pc) != "" {
								pType = canonicalPotionID(string(pc))
							}
						case *nbt.Compound:
							if potTag, ok := pc.Get("potion"); ok {
								if ps, ok := potTag.(nbt.String); ok && string(ps) != "" {
									pType = canonicalPotionID(string(ps))
								}
							}
						}
					}
				}
				if pType == "" {
					if pt, ok := ic.Get("Potion"); ok {
						if ps, ok := pt.(nbt.String); ok && string(ps) != "" {
							pType = canonicalPotionID(string(ps))
						}
					}
				}
				if pType == "" {
					pType = PotionWater
				}
				b.PotionTypes[slot] = pType
			}
		}
	}
	if b.BrewTime > 0 && !b.Items[BrewingStandSlotIngredient].IsEmpty() {
		b.ingredient = b.Items[BrewingStandSlotIngredient].ResolvedID()
	}
	return b, true
}

func (s *Server) brewingSidecarPath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "region", "brewing_stands.nbt")
}

func (s *Server) ensureBrewingLoadedLocked(bs *serverBrewingState) {
	if bs.loadedDisk {
		return
	}
	bs.loadedDisk = true
	if store := s.activeFurnaceStore(); store != nil {
		if comps, err := store.LoadAllBlockEntities(isBrewingStandBlockEntityID); err == nil {
			for _, comp := range comps {
				if b, valid := DecodeBrewingStandBlockEntityNBT(comp); valid {
					key := makeBrewingKey(b.Dimension, b.X, b.Y, b.Z)
					if _, exists := bs.stands[key]; !exists {
						cp := b.Clone()
						bs.stands[key] = &cp
					}
					bs.loadedChunk[brewingChunkKey{dim: key.dim, cx: int32(b.X >> 4), cz: int32(b.Z >> 4)}] = true
				}
			}
		}
	}
	path := s.brewingSidecarPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	_, parsedTag, err := nbt.UnmarshalNamed(data)
	if err != nil {
		return
	}
	root, ok := parsedTag.(*nbt.Compound)
	if !ok || root == nil {
		return
	}
	tag, ok := root.Get("block_entities")
	if !ok {
		return
	}
	var listElems []nbt.Tag
	switch v := tag.(type) {
	case nbt.List:
		listElems = v.Elems
	case *nbt.List:
		if v != nil {
			listElems = v.Elems
		}
	default:
		return
	}
	for _, elem := range listElems {
		comp, ok := elem.(*nbt.Compound)
		if !ok {
			continue
		}
		if b, valid := DecodeBrewingStandBlockEntityNBT(comp); valid {
			key := makeBrewingKey(b.Dimension, b.X, b.Y, b.Z)
			if _, exists := bs.stands[key]; !exists {
				cp := b.Clone()
				bs.stands[key] = &cp
			}
		}
	}
}

func (s *Server) ensureChunkBrewingLoadedLocked(bs *serverBrewingState, dim string, cx, cz int32) {
	s.ensureBrewingLoadedLocked(bs)
	normDim := world.NormalizeDimension(dim)
	ck := brewingChunkKey{dim: normDim, cx: cx, cz: cz}
	if bs.loadedChunk[ck] {
		return
	}
	bs.loadedChunk[ck] = true
	if s == nil {
		return
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	comps, err := cache.LoadChunkBlockEntities(cx, cz, isBrewingStandBlockEntityID)
	if err != nil {
		return
	}
	for _, comp := range comps {
		if b, valid := DecodeBrewingStandBlockEntityNBT(comp); valid {
			b.Dimension = normDim
			key := makeBrewingKey(normDim, b.X, b.Y, b.Z)
			if _, exists := bs.stands[key]; !exists {
				cp := b.Clone()
				bs.stands[key] = &cp
			}
		}
	}
}

// LoadBrewingStands loads all persisted brewing stand block entities from disk
// and synchronizes their `has_bottle_0..2` block state properties and comparators.
func (s *Server) LoadBrewingStands() error {
	if s == nil {
		return nil
	}
	bs := s.brewingState()
	bs.mu.Lock()
	bs.loadedDisk = false
	bs.loadedChunk = make(map[brewingChunkKey]bool)
	s.ensureBrewingLoadedLocked(bs)
	var loaded []BrewingStandBlockEntity
	for _, stand := range bs.stands {
		if stand != nil {
			loaded = append(loaded, stand.Clone())
		}
	}
	bs.mu.Unlock()

	for _, stand := range loaded {
		s.BindNoteBlockAndJukeboxRedstone(stand.Dimension)
		s.updateBrewingStandBottleBlockStateInDim(stand.Dimension, stand.X, stand.Y, stand.Z, stand.Items)
		s.updateHopperComparatorsAndBroadcast(stand.Dimension, stand.X, stand.Y, stand.Z)
	}
	return nil
}

// ChunkBrewingStandBlockEntitiesNBT returns vanilla `block_entities` NBT compounds
// for all brewing stands in chunk (cx, cz) of dim.
func (s *Server) ChunkBrewingStandBlockEntitiesNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.brewingState()
	bs.mu.Lock()
	s.ensureChunkBrewingLoadedLocked(bs, normDim, cx, cz)
	var out []*nbt.Compound
	for k, stand := range bs.stands {
		if k.dim != normDim || stand == nil {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			out = append(out, EncodeBrewingStandBlockEntityNBT(stand.Clone()))
		}
	}
	bs.mu.Unlock()
	return out
}

// SaveChunkBrewingStands persists all brewing stands in chunk (cx, cz) of dim
// into the chunk's `block_entities` NBT list.
func (s *Server) SaveChunkBrewingStands(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	comps := s.ChunkBrewingStandBlockEntitiesNBT(normDim, cx, cz)
	return cache.SaveChunkBlockEntities(cx, cz, isBrewingStandBlockEntityID, comps)
}

// UnloadChunkBrewingStands persists and removes all brewing stands in chunk
// (cx, cz) of dim from runtime memory and returns their serialized NBT compounds.
func (s *Server) UnloadChunkBrewingStands(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.brewingState()
	bs.mu.Lock()
	var out []*nbt.Compound
	for k, stand := range bs.stands {
		if k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			if stand != nil {
				out = append(out, EncodeBrewingStandBlockEntityNBT(stand.Clone()))
			}
			delete(bs.stands, k)
		}
	}
	bs.loadedChunk[brewingChunkKey{dim: normDim, cx: cx, cz: cz}] = true
	bs.mu.Unlock()

	if cache := s.DimensionChunks(normDim); cache != nil {
		_ = cache.SaveChunkBlockEntities(cx, cz, isBrewingStandBlockEntityID, out)
	}
	return out
}

// ReloadChunkBrewingStands reloads brewing stand block entities for chunk (cx, cz)
// of dim from disk and synchronizes their bottle block states and comparators.
func (s *Server) ReloadChunkBrewingStands(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.brewingState()
	bs.mu.Lock()
	delete(bs.loadedChunk, brewingChunkKey{dim: normDim, cx: cx, cz: cz})
	s.ensureChunkBrewingLoadedLocked(bs, normDim, cx, cz)
	var loaded []BrewingStandBlockEntity
	for k, stand := range bs.stands {
		if k.dim == normDim && int32(k.x>>4) == cx && int32(k.z>>4) == cz && stand != nil {
			loaded = append(loaded, stand.Clone())
		}
	}
	bs.mu.Unlock()

	for _, stand := range loaded {
		s.BindNoteBlockAndJukeboxRedstone(stand.Dimension)
		s.updateBrewingStandBottleBlockStateInDim(stand.Dimension, stand.X, stand.Y, stand.Z, stand.Items)
		s.updateHopperComparatorsAndBroadcast(stand.Dimension, stand.X, stand.Y, stand.Z)
	}
	return nil
}

// LoadChunkBrewingStandBlockEntitiesNBT loads brewing stand block entities from
// a chunk's `block_entities` NBT list and syncs their `has_bottle_0..2` block states.
func (s *Server) LoadChunkBrewingStandBlockEntitiesNBT(dim string, list []*nbt.Compound) int {
	if s == nil || len(list) == 0 {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.brewingState()
	bs.mu.Lock()
	var loaded []BrewingStandBlockEntity
	for _, c := range list {
		b, valid := DecodeBrewingStandBlockEntityNBT(c)
		if !valid {
			continue
		}
		if b.Dimension == "" {
			b.Dimension = normDim
		} else {
			b.Dimension = world.NormalizeDimension(b.Dimension)
		}
		key := makeBrewingKey(b.Dimension, b.X, b.Y, b.Z)
		cp := b.Clone()
		bs.stands[key] = &cp
		loaded = append(loaded, cp)
	}
	bs.mu.Unlock()

	for _, stand := range loaded {
		s.BindNoteBlockAndJukeboxRedstone(stand.Dimension)
		s.updateBrewingStandBottleBlockStateInDim(stand.Dimension, stand.X, stand.Y, stand.Z, stand.Items)
		s.updateHopperComparatorsAndBroadcast(stand.Dimension, stand.X, stand.Y, stand.Z)
	}
	return len(loaded)
}

// SaveBrewingStands persists all tracked brewing stand block entities to disk
// when world persistence is enabled.
func (s *Server) SaveBrewingStands() error {
	if s == nil {
		return nil
	}
	bs := s.brewingState()
	bs.mu.Lock()
	s.ensureBrewingLoadedLocked(bs)
	list := make([]BrewingStandBlockEntity, 0, len(bs.stands))
	byChunk := make(map[brewingChunkKey][]*nbt.Compound)
	for ck := range bs.loadedChunk {
		byChunk[ck] = nil
	}
	for _, stand := range bs.stands {
		if stand != nil {
			cp := stand.Clone()
			list = append(list, cp)
			ck := brewingChunkKey{dim: cp.Dimension, cx: int32(cp.X >> 4), cz: int32(cp.Z >> 4)}
			byChunk[ck] = append(byChunk[ck], EncodeBrewingStandBlockEntityNBT(cp))
		}
	}
	bs.mu.Unlock()

	var firstErr error
	for ck, comps := range byChunk {
		if cache := s.DimensionChunks(ck.dim); cache != nil {
			if err := cache.SaveChunkBlockEntities(ck.cx, ck.cz, isBrewingStandBlockEntityID, comps); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}

	path := s.brewingSidecarPath()
	if path == "" {
		return firstErr
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Dimension != list[j].Dimension {
			return list[i].Dimension < list[j].Dimension
		}
		if list[i].Y != list[j].Y {
			return list[i].Y < list[j].Y
		}
		if list[i].Z != list[j].Z {
			return list[i].Z < list[j].Z
		}
		return list[i].X < list[j].X
	})

	elems := make([]nbt.Tag, 0, len(list))
	for _, stand := range list {
		elems = append(elems, EncodeBrewingStandBlockEntityNBT(stand))
	}
	root := nbt.NewCompound().Set("block_entities", nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}
