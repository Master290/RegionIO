package server

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// --- Beehive BlockEntity NBT & File Persistence ---

func isBeehiveBlockEntityID(id string) bool {
	return canonicalResourceName(id) == "minecraft:beehive"
}

// vanillaIgnoredBeeEntityTags mirrors BeehiveBlockEntity.IGNORED_BEE_TAGS in
// Minecraft 26.1.2 (26 transient entity tags stripped when storing a bee inside
// a beehive's `entity_data` TypedEntityData).
var vanillaIgnoredBeeEntityTags = map[string]bool{
	"Air":                        true,
	"drop_chances":               true,
	"equipment":                  true,
	"Brain":                      true,
	"CanPickUpLoot":              true,
	"DeathTime":                  true,
	"fall_distance":              true,
	"FallFlying":                 true,
	"Fire":                       true,
	"HurtByTimestamp":            true,
	"HurtTime":                   true,
	"LeftHanded":                 true,
	"Motion":                     true,
	"NoGravity":                  true,
	"OnGround":                   true,
	"PortalCooldown":             true,
	"Pos":                        true,
	"Rotation":                   true,
	"sleeping_pos":               true,
	"CannotEnterHiveTicks":       true,
	"TicksSincePollination":      true,
	"CropsGrownSincePollination": true,
	"hive_pos":                   true,
	"Passengers":                 true,
	"leash":                      true,
	"UUID":                       true,
}

func cloneBeeEntityDataFiltered(src *nbt.Compound) *nbt.Compound {
	dst := nbt.NewCompound()
	if src == nil {
		return dst
	}
	for _, k := range src.Keys() {
		if vanillaIgnoredBeeEntityTags[k] {
			continue
		}
		if v, ok := src.Get(k); ok && v != nil {
			dst.Set(k, world.CloneNBTTag(v))
		}
	}
	return dst
}

func encodeBeeOccupantEntityData(occ BeehiveOccupant) *nbt.Compound {
	var ed *nbt.Compound
	if occ.EntityData != nil {
		ed = cloneBeeEntityDataFiltered(occ.EntityData)
	} else {
		ed = nbt.NewCompound()
	}
	typeName := occ.TypeName
	if typeName == "" {
		typeName = MobTypeBee
	}
	ed.Set("id", nbt.String(canonicalResourceName(typeName)))

	if occ.EntityData == nil {
		if occ.HasNectar {
			ed.Set("HasNectar", nbt.Byte(1))
		}
		if occ.Health > 0 && occ.Health != DefaultBeeMaxHealth {
			ed.Set("Health", nbt.Float(occ.Health))
		}
		if occ.IsBaby || occ.AgeTicks != 0 {
			age := occ.AgeTicks
			if occ.IsBaby && age >= 0 {
				age = -24000
			}
			ed.Set("Age", nbt.Int(int32(age)))
		}
		if occ.CustomName != "" {
			ed.Set("CustomName", nbt.String(occ.CustomName))
		}
	} else {
		if occ.HasNectar {
			ed.Set("HasNectar", nbt.Byte(1))
		} else if _, hasKey := ed.Get("HasNectar"); hasKey {
			ed.Set("HasNectar", nbt.Byte(0))
		}
		if occ.CustomName != "" {
			if _, hasCN := ed.Get("CustomName"); !hasCN {
				ed.Set("CustomName", nbt.String(occ.CustomName))
			}
		}
	}
	return ed
}

// EncodeBeehiveBlockEntityNBT encodes a `BeehiveBlockEntity` into an exact
// vanilla 26.1.2 `minecraft:beehive` block entity NBT compound:
//   - `id`: `"minecraft:beehive"` (used for BOTH `beehive` and `bee_nest` in 26.1.2)
//   - `x`, `y`, `z`, `keepPacked: 0b`
//   - `bees`: list of `{entity_data, ticks_in_hive, min_ticks_in_hive}`
//   - optional `flower_pos`: `IntArray[3]`
func EncodeBeehiveBlockEntityNBT(be *BeehiveBlockEntity) *nbt.Compound {
	if be == nil {
		return nil
	}
	c := nbt.NewCompound()
	c.Set("id", nbt.String("minecraft:beehive"))
	c.Set("x", nbt.Int(int32(be.X)))
	c.Set("y", nbt.Int(int32(be.Y)))
	c.Set("z", nbt.Int(int32(be.Z)))
	c.Set("keepPacked", nbt.Byte(0))
	if be.FlowerPos != nil {
		c.Set("flower_pos", nbt.IntArray{int32(be.FlowerPos[0]), int32(be.FlowerPos[1]), int32(be.FlowerPos[2])})
	}
	beeTags := make([]nbt.Tag, 0, len(be.Occupants))
	for _, occ := range be.Occupants {
		bc := nbt.NewCompound()
		bc.Set("entity_data", encodeBeeOccupantEntityData(occ))
		bc.Set("ticks_in_hive", nbt.Int(int32(occ.TicksInHive)))
		minTicks := occ.MinOccupationTicks
		if minTicks <= 0 {
			if occ.HasNectar {
				minTicks = BeeMinOccupationTicksNectar
			} else {
				minTicks = BeeMinOccupationTicksNoNectar
			}
		}
		bc.Set("min_ticks_in_hive", nbt.Int(int32(minTicks)))
		beeTags = append(beeTags, bc)
	}
	elemID := byte(nbt.TagEnd)
	if len(beeTags) > 0 {
		elemID = nbt.TagCompound
	}
	c.Set("bees", nbt.List{ElemID: elemID, Elems: beeTags})
	if be.ComponentsTag != nil && be.ComponentsTag.Len() > 0 {
		c.Set("components", world.CloneNBTCompound(be.ComponentsTag))
	}
	return c
}

// DecodeBeehiveBlockEntityNBT decodes a `BeehiveBlockEntity` from a vanilla
// 26.1.2 `minecraft:beehive` NBT compound.
func DecodeBeehiveBlockEntityNBT(dimension string, comp *nbt.Compound) (*BeehiveBlockEntity, bool) {
	if comp == nil {
		return nil, false
	}
	idTag, ok := comp.Get("id")
	if !ok {
		return nil, false
	}
	idStr, ok := idTag.(nbt.String)
	if !ok || canonicalResourceName(string(idStr)) != "minecraft:beehive" {
		return nil, false
	}
	xTag, okX := comp.Get("x")
	yTag, okY := comp.Get("y")
	zTag, okZ := comp.Get("z")
	xi, okX := xTag.(nbt.Int)
	yi, okY := yTag.(nbt.Int)
	zi, okZ := zTag.(nbt.Int)
	if !okX || !okY || !okZ {
		return nil, false
	}
	be := &BeehiveBlockEntity{
		Dimension: world.NormalizeDimension(dimension),
		X:         int(xi),
		Y:         int(yi),
		Z:         int(zi),
		BlockName: "minecraft:beehive",
	}
	if bnTag, ok := comp.Get("block_name"); ok {
		if bnStr, ok := bnTag.(nbt.String); ok && bnStr != "" {
			be.BlockName = canonicalResourceName(string(bnStr))
		}
	}
	if fpTag, ok := comp.Get("flower_pos"); ok {
		if arr, ok := fpTag.(nbt.IntArray); ok && len(arr) == 3 {
			fp := [3]int{int(arr[0]), int(arr[1]), int(arr[2])}
			be.FlowerPos = &fp
		}
	}
	if rawComp, ok := comp.Get("components"); ok {
		if cc, isComp := rawComp.(*nbt.Compound); isComp && cc != nil && cc.Len() > 0 {
			be.ComponentsTag = world.CloneNBTCompound(cc)
		}
	}
	if beesTag, ok := comp.Get("bees"); ok {
		if list, ok := beesTag.(nbt.List); ok {
			for _, elem := range list.Elems {
				bc, ok := elem.(*nbt.Compound)
				if !ok || bc == nil || len(be.Occupants) >= BeeMaxHiveOccupants {
					continue
				}
				occ := BeehiveOccupant{
					TypeName:           MobTypeBee,
					MinOccupationTicks: BeeMinOccupationTicksNoNectar,
					Health:             DefaultBeeMaxHealth,
				}
				if tTag, ok := bc.Get("ticks_in_hive"); ok {
					if ti, ok := tTag.(nbt.Int); ok {
						occ.TicksInHive = int(ti)
					}
				}
				if mTag, ok := bc.Get("min_ticks_in_hive"); ok {
					if mi, ok := mTag.(nbt.Int); ok && mi > 0 {
						occ.MinOccupationTicks = int(mi)
					}
				} else if mLegacy, ok := bc.Get("min_occupation_ticks"); ok {
					if mi, ok := mLegacy.(nbt.Int); ok && mi > 0 {
						occ.MinOccupationTicks = int(mi)
					}
				}
				if edTag, ok := bc.Get("entity_data"); ok {
					if edComp, isComp := edTag.(*nbt.Compound); isComp && edComp != nil {
						occ.EntityData = cloneBeeEntityDataFiltered(edComp)
						if idVal, ok := nbtGetString(edComp, "id"); ok && idVal != "" {
							occ.TypeName = canonicalResourceName(idVal)
						}
						if nTag, ok := edComp.Get("HasNectar"); ok {
							if nb, ok := nTag.(nbt.Byte); ok && nb != 0 {
								occ.HasNectar = true
							}
						}
						if hTag, ok := edComp.Get("Health"); ok {
							switch hv := hTag.(type) {
							case nbt.Float:
								if hv > 0 {
									occ.Health = float32(hv)
								}
							case nbt.Double:
								if hv > 0 {
									occ.Health = float32(hv)
								}
							}
						}
						if aTag, ok := edComp.Get("Age"); ok {
							if ai, ok := aTag.(nbt.Int); ok {
								occ.AgeTicks = int(ai)
								if ai < 0 {
									occ.IsBaby = true
								}
							}
						}
						if cnTag, ok := edComp.Get("CustomName"); ok && cnTag != nil {
							occ.CustomName = world.ExtractCustomNameFromNBTTag(cnTag)
						}
					}
				} else {
					if idVal, ok := nbtGetString(bc, "id"); ok && idVal != "" {
						occ.TypeName = canonicalResourceName(idVal)
					}
					if nTag, ok := bc.Get("has_nectar"); ok {
						if nb, ok := nTag.(nbt.Byte); ok && nb != 0 {
							occ.HasNectar = true
						}
					}
					if bTag, ok := bc.Get("is_baby"); ok {
						if bb, ok := bTag.(nbt.Byte); ok && bb != 0 {
							occ.IsBaby = true
						}
					}
					if aTag, ok := bc.Get("age_ticks"); ok {
						if ai, ok := aTag.(nbt.Int); ok {
							occ.AgeTicks = int(ai)
						}
					}
					if hTag, ok := bc.Get("health"); ok {
						if hf, ok := hTag.(nbt.Float); ok && hf > 0 {
							occ.Health = float32(hf)
						}
					}
					if cnTag, ok := bc.Get("CustomName"); ok && cnTag != nil {
						occ.CustomName = world.ExtractCustomNameFromNBTTag(cnTag)
					}
				}
				be.Occupants = append(be.Occupants, occ)
			}
		}
	}
	return be, true
}

func (s *Server) ensureBeehivesLoaded() {
	if s == nil {
		return
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return
	}
	mgr.mu.RLock()
	already := mgr.loadedStore
	mgr.mu.RUnlock()
	if already {
		return
	}
	mgr.mu.Lock()
	if mgr.loadedStore {
		mgr.mu.Unlock()
		return
	}
	mgr.loadedStore = true
	var loadedPositions [][3]int
	if store := s.activeFurnaceStore(); store != nil {
		if comps, err := store.LoadAllBlockEntities(isBeehiveBlockEntityID); err == nil {
			for _, comp := range comps {
				be, ok := DecodeBeehiveBlockEntityNBT(world.DimensionOverworld, comp)
				if !ok || be == nil {
					continue
				}
				key := beeHivePosKey{Dimension: world.DimensionOverworld, X: be.X, Y: be.Y, Z: be.Z}
				if _, exists := mgr.hives[key]; !exists {
					mgr.hives[key] = be
				}
				mgr.loadedChunk[beeChunkKey{dim: world.DimensionOverworld, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}] = true
				loadedPositions = append(loadedPositions, [3]int{be.X, be.Y, be.Z})
			}
		}
	}
	mgr.mu.Unlock()
	if len(loadedPositions) > 0 {
		if cache := s.DimensionChunks(world.DimensionOverworld); cache != nil && cache.IsChunkLoaded(int32(loadedPositions[0][0]>>4), int32(loadedPositions[0][2]>>4)) {
			for _, pos := range loadedPositions {
				if cache.IsChunkLoaded(int32(pos[0]>>4), int32(pos[2]>>4)) {
					cache.RemoveStructureBlockEntity(pos[0], pos[1], pos[2])
				}
			}
		}
	}
}

func (s *Server) ensureChunkBeehivesLoaded(dimension string, cx, cz int32) {
	if s == nil {
		return
	}
	s.ensureBeehivesLoaded()
	mgr := s.BeeStates()
	if mgr == nil {
		return
	}
	normDim := world.NormalizeDimension(dimension)
	ck := beeChunkKey{dim: normDim, cx: cx, cz: cz}
	mgr.mu.RLock()
	already := mgr.loadedChunk[ck]
	mgr.mu.RUnlock()
	if already {
		return
	}
	cache := s.DimensionChunks(normDim)
	var comps []*nbt.Compound
	if cache != nil {
		comps, _ = cache.LoadChunkBlockEntities(cx, cz, isBeehiveBlockEntityID)
	}
	mgr.mu.Lock()
	if mgr.loadedChunk[ck] {
		mgr.mu.Unlock()
		return
	}
	mgr.loadedChunk[ck] = true
	var removeSBE [][3]int
	for _, comp := range comps {
		be, ok := DecodeBeehiveBlockEntityNBT(normDim, comp)
		if !ok || be == nil {
			continue
		}
		if cache != nil && cache.IsChunkLoaded(cx, cz) {
			if st := cache.GetBlock(be.X, be.Y, be.Z); IsBeehiveOrNestBlockState(st) {
				be.BlockName = canonicalResourceName(world.BlockName(st))
			}
		}
		key := beeHivePosKey{Dimension: normDim, X: be.X, Y: be.Y, Z: be.Z}
		if _, exists := mgr.hives[key]; !exists {
			mgr.hives[key] = be
		}
		removeSBE = append(removeSBE, [3]int{be.X, be.Y, be.Z})
	}
	mgr.mu.Unlock()
	if cache != nil {
		for _, pos := range removeSBE {
			cache.RemoveStructureBlockEntity(pos[0], pos[1], pos[2])
		}
	}
}

func (s *Server) scanLoadedChunkBeehiveBlocks(dimension string, cx, cz int32) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil || !cache.IsChunkLoaded(cx, cz) {
		return
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return
	}
	for _, entry := range cache.LoadedChunkMatchingBlocks(cx, cz, IsBeehiveOrNestBlockState) {
		wx, y, wz, st := entry[0], entry[1], entry[2], uint16(entry[3])
		_ = s.HydrateNaturalBeehiveAt(normDim, wx, y, wz, nil)
		key := beeHivePosKey{Dimension: normDim, X: wx, Y: y, Z: wz}
		mgr.mu.Lock()
		if existing := mgr.hives[key]; existing == nil {
			mgr.hives[key] = &BeehiveBlockEntity{
				Dimension: normDim,
				X:         wx,
				Y:         y,
				Z:         wz,
				BlockName: canonicalResourceName(world.BlockName(st)),
			}
		} else {
			existing.BlockName = canonicalResourceName(world.BlockName(st))
		}
		mgr.mu.Unlock()
	}
}

// ChunkBeehiveBlockEntitiesNBT returns NBT compounds for all `BeehiveBlockEntity`
// instances in chunk (cx, cz) of dimension without removing them from memory.
func (s *Server) ChunkBeehiveBlockEntitiesNBT(dimension string, cx, cz int32) []*nbt.Compound {
	mgr := s.BeeStates()
	if s == nil || mgr == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	s.ensureChunkBeehivesLoaded(normDim, cx, cz)
	s.scanLoadedChunkBeehiveBlocks(normDim, cx, cz)

	cache := s.DimensionChunks(normDim)
	chunkLoaded := cache != nil && cache.IsChunkLoaded(cx, cz)

	mgr.mu.RLock()
	var keys []beeHivePosKey
	for key, be := range mgr.hives {
		if key.Dimension != normDim || be == nil {
			continue
		}
		if int32(key.X>>4) != cx || int32(key.Z>>4) != cz {
			continue
		}
		if chunkLoaded {
			st := cache.GetBlock(key.X, key.Y, key.Z)
			if st != world.StateAir && !IsBeehiveOrNestBlockState(st) {
				continue
			}
		}
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Y != keys[j].Y {
			return keys[i].Y < keys[j].Y
		}
		if keys[i].X != keys[j].X {
			return keys[i].X < keys[j].X
		}
		return keys[i].Z < keys[j].Z
	})
	out := make([]*nbt.Compound, 0, len(keys))
	for _, key := range keys {
		if c := EncodeBeehiveBlockEntityNBT(mgr.hives[key]); c != nil {
			out = append(out, c)
		}
	}
	mgr.mu.RUnlock()
	return out
}

// SaveChunkBeehives writes all `minecraft:beehive` block entities in chunk
// (cx, cz) of dimension into the chunk's Anvil `block_entities` list.
func (s *Server) SaveChunkBeehives(dimension string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	comps := s.ChunkBeehiveBlockEntitiesNBT(normDim, cx, cz)
	return cache.SaveChunkBlockEntities(cx, cz, isBeehiveBlockEntityID, comps)
}

// UnloadChunkBeehiveBlockEntities removes and returns NBT compounds for all
// `BeehiveBlockEntity` instances in chunk (cx, cz) of dimension, persisting them
// to the chunk's `block_entities` list first.
func (s *Server) UnloadChunkBeehiveBlockEntities(dimension string, cx, cz int32) []*nbt.Compound {
	mgr := s.BeeStates()
	if s == nil || mgr == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	out := s.ChunkBeehiveBlockEntitiesNBT(normDim, cx, cz)
	if cache := s.DimensionChunks(normDim); cache != nil {
		_ = cache.SaveChunkBlockEntities(cx, cz, isBeehiveBlockEntityID, out)
	}
	mgr.mu.Lock()
	for key := range mgr.hives {
		if key.Dimension == normDim && int32(key.X>>4) == cx && int32(key.Z>>4) == cz {
			delete(mgr.hives, key)
		}
	}
	mgr.loadedChunk[beeChunkKey{dim: normDim, cx: cx, cz: cz}] = true
	mgr.mu.Unlock()
	return out
}

// ReloadChunkBeehives reloads `BeehiveBlockEntity` instances in chunk (cx, cz)
// of dimension from the chunk's Anvil `block_entities` list.
func (s *Server) ReloadChunkBeehives(dimension string, cx, cz int32) error {
	mgr := s.BeeStates()
	if s == nil || mgr == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	mgr.mu.Lock()
	for key := range mgr.hives {
		if key.Dimension == normDim && int32(key.X>>4) == cx && int32(key.Z>>4) == cz {
			delete(mgr.hives, key)
		}
	}
	delete(mgr.loadedChunk, beeChunkKey{dim: normDim, cx: cx, cz: cz})
	mgr.mu.Unlock()
	s.ensureChunkBeehivesLoaded(normDim, cx, cz)
	return nil
}

// LoadChunkBeehiveBlockEntitiesNBT restores `BeehiveBlockEntity` instances in dimension from chunk NBT compounds.
func (s *Server) LoadChunkBeehiveBlockEntitiesNBT(dimension string, compounds []*nbt.Compound) {
	mgr := s.BeeStates()
	if s == nil || mgr == nil || len(compounds) == 0 {
		return
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	var removeSBE [][3]int
	mgr.mu.Lock()
	for _, comp := range compounds {
		be, ok := DecodeBeehiveBlockEntityNBT(normDim, comp)
		if !ok || be == nil {
			continue
		}
		if cache != nil && cache.IsChunkLoaded(int32(be.X>>4), int32(be.Z>>4)) {
			if st := cache.GetBlock(be.X, be.Y, be.Z); IsBeehiveOrNestBlockState(st) {
				be.BlockName = canonicalResourceName(world.BlockName(st))
			}
		}
		key := beeHivePosKey{Dimension: normDim, X: be.X, Y: be.Y, Z: be.Z}
		mgr.hives[key] = be
		mgr.loadedChunk[beeChunkKey{dim: normDim, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}] = true
		removeSBE = append(removeSBE, [3]int{be.X, be.Y, be.Z})
	}
	mgr.mu.Unlock()
	if cache != nil {
		for _, pos := range removeSBE {
			cache.RemoveStructureBlockEntity(pos[0], pos[1], pos[2])
		}
	}
}

// SaveBeehives flushes all `minecraft:beehive` block entities across all
// dimensions into their chunks' Anvil `block_entities` lists.
func (s *Server) SaveBeehives() error {
	if s == nil {
		return nil
	}
	s.ensureBeehivesLoaded()
	mgr := s.BeeStates()
	if mgr == nil {
		return nil
	}
	chunks := make(map[beeChunkKey]struct{})
	mgr.mu.RLock()
	for ck := range mgr.loadedChunk {
		chunks[ck] = struct{}{}
	}
	for k := range mgr.hives {
		chunks[beeChunkKey{dim: k.Dimension, cx: int32(k.X >> 4), cz: int32(k.Z >> 4)}] = struct{}{}
	}
	mgr.mu.RUnlock()
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		if cache := s.loadedDimensionCache(dim); cache != nil {
			for _, coord := range cache.LoadedChunkCoords() {
				ck := beeChunkKey{dim: dim, cx: coord[0], cz: coord[1]}
				if _, ok := chunks[ck]; ok {
					continue
				}
				if len(cache.LoadedChunkMatchingBlocks(coord[0], coord[1], IsBeehiveOrNestBlockState)) > 0 {
					chunks[ck] = struct{}{}
				}
			}
		}
	}
	var firstErr error
	for ck := range chunks {
		if err := s.SaveChunkBeehives(ck.dim, ck.cx, ck.cz); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// LoadBeehives loads persisted `minecraft:beehive` block entities from the world store.
func (s *Server) LoadBeehives() error {
	if s == nil {
		return nil
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return nil
	}
	mgr.mu.Lock()
	mgr.loadedStore = false
	mgr.mu.Unlock()
	s.ensureBeehivesLoaded()
	return nil
}

type persistedBeeSnapshot struct {
	Dimension                  string  `json:"dimension"`
	X                          float64 `json:"x"`
	Y                          float64 `json:"y"`
	Z                          float64 `json:"z"`
	Yaw                        float32 `json:"yaw"`
	Pitch                      float32 `json:"pitch"`
	Health                     float32 `json:"health"`
	IsBaby                     bool    `json:"is_baby,omitempty"`
	AgeTicks                   int     `json:"age_ticks,omitempty"`
	HasNectar                  bool    `json:"has_nectar,omitempty"`
	HasStung                   bool    `json:"has_stung,omitempty"`
	TimeSinceSting             int     `json:"time_since_sting,omitempty"`
	DeathAfterStingTicks       int     `json:"death_after_sting_ticks,omitempty"`
	HiveDimension              string  `json:"hive_dimension,omitempty"`
	HasHivePos                 bool    `json:"has_hive_pos,omitempty"`
	HiveX                      int     `json:"hive_x,omitempty"`
	HiveY                      int     `json:"hive_y,omitempty"`
	HiveZ                      int     `json:"hive_z,omitempty"`
	HasFlowerPos               bool    `json:"has_flower_pos,omitempty"`
	FlowerX                    int     `json:"flower_x,omitempty"`
	FlowerY                    int     `json:"flower_y,omitempty"`
	FlowerZ                    int     `json:"flower_z,omitempty"`
	CropsGrownSincePollination int     `json:"crops_grown,omitempty"`
	CustomName                 string  `json:"custom_name,omitempty"`
}

type persistedHiveSnapshot struct {
	Dimension string            `json:"dimension"`
	X         int               `json:"x"`
	Y         int               `json:"y"`
	Z         int               `json:"z"`
	BlockName string            `json:"block_name"`
	FlowerPos *[3]int           `json:"flower_pos,omitempty"`
	Occupants []BeehiveOccupant `json:"occupants"`
}

type persistedBeesAndBeehivesFile struct {
	Bees  []persistedBeeSnapshot  `json:"bees"`
	Hives []persistedHiveSnapshot `json:"hives"`
}

// SaveBeesAndBeehivesFile saves all active `minecraft:bee` entities and `BeehiveBlockEntity`
// occupants/flower positions to a JSON file so bees and beehives persist across server restarts.
func (s *Server) SaveBeesAndBeehivesFile(path string) error {
	if s == nil || strings.TrimSpace(path) == "" {
		return errors.New("bee: invalid server or file path")
	}
	mgr := s.BeeStates()
	var payload persistedBeesAndBeehivesFile
	if s.entities != nil {
		allEnts := s.entities.AppendAll(nil)
		for i := range allEnts {
			ent := &allEnts[i]
			if canonicalResourceName(ent.TypeName) != MobTypeBee {
				continue
			}
			st, _ := s.BeeStateFor(ent.ID)
			payload.Bees = append(payload.Bees, persistedBeeSnapshot{
				Dimension:                  ent.EffectiveDimension(),
				X:                          ent.X,
				Y:                          ent.Y,
				Z:                          ent.Z,
				Yaw:                        ent.Yaw,
				Pitch:                      ent.Pitch,
				Health:                     s.MobHealth(ent.ID),
				IsBaby:                     s.IsMobBaby(ent.ID),
				AgeTicks:                   s.MobAge(ent.ID),
				HasNectar:                  st.HasNectar,
				HasStung:                   st.HasStung,
				TimeSinceSting:             st.TimeSinceSting,
				DeathAfterStingTicks:       st.DeathAfterStingTicks,
				HiveDimension:              st.HiveDimension,
				HasHivePos:                 st.HasHivePos,
				HiveX:                      st.HiveX,
				HiveY:                      st.HiveY,
				HiveZ:                      st.HiveZ,
				HasFlowerPos:               st.HasFlowerPos,
				FlowerX:                    st.FlowerX,
				FlowerY:                    st.FlowerY,
				FlowerZ:                    st.FlowerZ,
				CropsGrownSincePollination: st.CropsGrownSincePollination,
				CustomName:                 st.CustomName,
			})
		}
	}
	if mgr != nil {
		mgr.mu.RLock()
		for _, be := range mgr.hives {
			if be == nil {
				continue
			}
			var fpCopy *[3]int
			if be.FlowerPos != nil {
				fp := *be.FlowerPos
				fpCopy = &fp
			}
			occs := make([]BeehiveOccupant, len(be.Occupants))
			copy(occs, be.Occupants)
			payload.Hives = append(payload.Hives, persistedHiveSnapshot{
				Dimension: be.Dimension,
				X:         be.X,
				Y:         be.Y,
				Z:         be.Z,
				BlockName: be.BlockName,
				FlowerPos: fpCopy,
				Occupants: occs,
			})
		}
		mgr.mu.RUnlock()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw, 0o644)
}

// LoadBeesAndBeehivesFile restores `minecraft:bee` entities and `BeehiveBlockEntity`
// occupants/flower positions from a JSON file written by SaveBeesAndBeehivesFile.
func (s *Server) LoadBeesAndBeehivesFile(path string) error {
	if s == nil || strings.TrimSpace(path) == "" {
		return errors.New("bee: invalid server or file path")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var payload persistedBeesAndBeehivesFile
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	mgr := s.BeeStates()
	if mgr != nil {
		mgr.mu.Lock()
		for _, hs := range payload.Hives {
			normDim := world.NormalizeDimension(hs.Dimension)
			key := beeHivePosKey{Dimension: normDim, X: hs.X, Y: hs.Y, Z: hs.Z}
			var fpCopy *[3]int
			if hs.FlowerPos != nil {
				fp := *hs.FlowerPos
				fpCopy = &fp
			}
			occs := make([]BeehiveOccupant, len(hs.Occupants))
			copy(occs, hs.Occupants)
			mgr.hives[key] = &BeehiveBlockEntity{
				Dimension: normDim,
				X:         hs.X,
				Y:         hs.Y,
				Z:         hs.Z,
				BlockName: hs.BlockName,
				FlowerPos: fpCopy,
				Occupants: occs,
			}
		}
		mgr.mu.Unlock()
	}
	for _, bs := range payload.Bees {
		id, err := s.SpawnBee(bs.Dimension, bs.X, bs.Y, bs.Z, bs.IsBaby)
		if err != nil || id <= 0 {
			continue
		}
		if bs.Health > 0 {
			s.SetMobHealth(id, bs.Health)
		}
		if bs.IsBaby && bs.AgeTicks < 0 {
			s.SetMobAge(id, bs.AgeTicks)
		}
		if mgr != nil {
			mgr.mu.Lock()
			if st := mgr.bees[id]; st != nil {
				st.HasNectar = bs.HasNectar
				st.HasStung = bs.HasStung
				st.TimeSinceSting = bs.TimeSinceSting
				if bs.DeathAfterStingTicks > 0 {
					st.DeathAfterStingTicks = bs.DeathAfterStingTicks
				}
				st.HiveDimension = bs.HiveDimension
				st.HasHivePos = bs.HasHivePos
				st.HiveX, st.HiveY, st.HiveZ = bs.HiveX, bs.HiveY, bs.HiveZ
				st.HasFlowerPos = bs.HasFlowerPos
				st.FlowerX, st.FlowerY, st.FlowerZ = bs.FlowerX, bs.FlowerY, bs.FlowerZ
				st.CropsGrownSincePollination = bs.CropsGrownSincePollination
				st.CustomName = bs.CustomName
			}
			mgr.mu.Unlock()
		}
		if ent := s.entities.Get(id); ent != nil {
			s.broadcastBeeMetadata(ent)
		}
	}
	return nil
}
