package server

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/server/persistence"
	"regionio/internal/world"
)

// --- Beehive BlockEntity NBT & File Persistence ---

func isBeehiveBlockEntityID(id string) bool {
	return persistence.IsBeehiveBlockEntityID(id)
}

func cloneBeeEntityDataFiltered(src *nbt.Compound) *nbt.Compound {
	return persistence.CloneBeeEntityDataFiltered(src)
}

func encodeBeeOccupantEntityData(occ BeehiveOccupant) *nbt.Compound {
	return persistence.EncodeBeeOccupantEntityData(occ)
}

// EncodeBeehiveBlockEntityNBT encodes a `BeehiveBlockEntity` into an exact
// vanilla 26.1.2 `minecraft:beehive` block entity NBT compound:
//   - `id`: `"minecraft:beehive"` (used for BOTH `beehive` and `bee_nest` in 26.1.2)
//   - `x`, `y`, `z`, `keepPacked: 0b`
//   - `bees`: list of `{entity_data, ticks_in_hive, min_ticks_in_hive}`
//   - optional `flower_pos`: `IntArray[3]`
func EncodeBeehiveBlockEntityNBT(be *BeehiveBlockEntity) *nbt.Compound {
	return persistence.EncodeBeehiveBlockEntityNBT(be)
}

// DecodeBeehiveBlockEntityNBT decodes a `BeehiveBlockEntity` from a vanilla
// 26.1.2 `minecraft:beehive` NBT compound.
func DecodeBeehiveBlockEntityNBT(dimension string, comp *nbt.Compound) (*BeehiveBlockEntity, bool) {
	return persistence.DecodeBeehiveBlockEntityNBT(dimension, comp)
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
