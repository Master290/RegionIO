// World and chunk block-entity/redstone/warden persistence along with world
// block interaction and per-tick simulation hooks (pressure plates, cauldrons,
// sculk sensors/shriekers/catalysts, scheduled block updates, and random ticks).
package server

import (
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

func (s *Server) dimensionChunksFast(normDim string) *world.Cache {
	if normDim == world.DimensionOverworld && s.chunks != nil {
		s.chunks.SetDimensionType(world.OverworldDimensionType)
		return s.chunks
	}
	return s.DimensionChunks(normDim)
}

type splitMix64Source uint64

func (s *splitMix64Source) Seed(seed int64) {
	*s = splitMix64Source(seed)
}

func (s *splitMix64Source) Uint64() uint64 {
	*s += 0x9e3779b97f4a7c15
	z := uint64(*s)
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (s *splitMix64Source) Int63() int64 {
	return int64(s.Uint64() &^ (1 << 63))
}

var tickRandPool = sync.Pool{
	New: func() any {
		return rand.New(new(splitMix64Source))
	},
}

func getTickRand(seed int64) *rand.Rand {
	r := tickRandPool.Get().(*rand.Rand)
	r.Seed(seed)
	return r
}

func putTickRand(r *rand.Rand) {
	if r != nil {
		tickRandPool.Put(r)
	}
}

// CountEntitiesAtBlock returns the total number of living players and active
// entities occupying block (x, y, z) in dim (used for pressure plate activation
// and weighted pressure plate signal calculation).
func (s *Server) CountEntitiesAtBlock(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	dim = fastNormalizeDim(dim)
	count := 0
	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	nPlayers := len(s.players)
	var players []*PlayerSession
	if nPlayers > 0 {
		if nPlayers <= len(playerBuf) {
			players = playerBuf[:0]
		} else {
			players = make([]*PlayerSession, 0, nPlayers)
		}
		for _, p := range s.players {
			if p != nil && p.joined.Load() {
				players = append(players, p)
			}
		}
	}
	s.playersMu.RUnlock()

	minY := float64(y) - 0.25
	maxY := float64(y) + 1.0
	for _, p := range players {
		p.mu.RLock()
		gm := p.gameMode
		health := p.health
		pos := p.position
		p.mu.RUnlock()
		if gm == GameModeSpectator || health <= 0 {
			continue
		}
		if int(math.Floor(pos[0])) != x || int(math.Floor(pos[2])) != z ||
			pos[1] < minY || pos[1] >= maxY {
			continue
		}
		if fastNormalizeDim(p.Dimension()) != dim {
			continue
		}
		count++
	}
	if s.entities != nil {
		cx := int32(x >> 4)
		cz := int32(z >> 4)
		s.entities.ForEachInChunkRange(cx, cz, 0, func(e world.Entity) {
			if int(math.Floor(e.X)) != x || int(math.Floor(e.Z)) != z ||
				e.Y < minY || e.Y >= maxY {
				return
			}
			if e.EffectiveDimension() != dim {
				return
			}
			count++
		})
	}
	return count
}

// StepPressurePlateAt updates any pressure plate at (x, y, z) in dim with the
// current entity/player count and broadcasts resulting block changes.
func (s *Server) StepPressurePlateAt(dim string, x, y, z int) {
	if s == nil {
		return
	}
	dim = fastNormalizeDim(dim)
	cache := s.dimensionChunksFast(dim)
	if cache == nil {
		return
	}
	state := cache.GetBlock(x, y, z)
	if !world.IsPressurePlateBlock(state) {
		return
	}
	count := s.CountEntitiesAtBlock(dim, x, y, z)
	if changed, res := cache.StepOnPressurePlate(x, y, z, count); changed && len(res.Changes) > 0 {
		s.broadcastDimensionBlockChanges(dim, cache, res.Changes, res.LightChanged)
		newState := cache.GetBlock(x, y, z)
		evType := GameEventBlockDeactivate
		if IsBlockActivatedState(newState) {
			evType = GameEventBlockActivate
		}
		s.EmitVibration(VibrationEvent{
			Dimension:     dim,
			Type:          evType,
			X:             float64(x) + 0.5,
			Y:             float64(y),
			Z:             float64(z) + 0.5,
			BlockOrItemID: world.BlockName(newState),
		})
	}
}

func (s *Server) redstoneRuntimeFilePath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "data", "redstone_runtime.dat")
}

// SaveRedstoneRuntimeFile persists scheduled block/fluid ticks, piston runtime,
// and observer retrigger runtime across all dimensions to <WorldDir>/data/redstone_runtime.dat.
func (s *Server) SaveRedstoneRuntimeFile() error {
	path := s.redstoneRuntimeFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	root := nbt.NewCompound()
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		cache := s.DimensionChunks(dim)
		if cache == nil {
			continue
		}
		root.Set(dim, cache.ExportRedstoneRuntimeNBT())
	}
	return writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644)
}

// LoadRedstoneRuntimeFile restores scheduled block/fluid ticks, piston runtime,
// and observer retrigger runtime across all dimensions from <WorldDir>/data/redstone_runtime.dat.
func (s *Server) LoadRedstoneRuntimeFile() error {
	path := s.redstoneRuntimeFilePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, rootTag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return err
	}
	root, ok := rootTag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		if tag, ok := root.Get(dim); ok {
			if comp, ok := tag.(*nbt.Compound); ok {
				if cache := s.DimensionChunks(dim); cache != nil {
					cache.ImportRedstoneRuntimeNBT(comp)
				}
			}
		}
	}
	return nil
}

// ChunkBlockEntitiesNBT returns all block entity NBT compounds belonging to
// chunk (cx, cz) in dimension without removing them from memory.
func (s *Server) ChunkBlockEntitiesNBT(dimension string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	dim := world.NormalizeDimension(dimension)
	out := s.ChunkSignAndLecternBlockEntitiesNBT(dim, cx, cz)
	out = append(out, s.ChunkBannerBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkStorageBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkBeehiveBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkHopperBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkDispenserBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkFurnaceBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkCampfireBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkBrewingStandBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkCrafterBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkChiseledBookshelfBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkDecoratedPotBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkJukeboxBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkBeaconBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkConduitBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkSculkBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkCopperBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkBellBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ExportChunkTrialSpawnersAndVaultsNBT(dim, cx, cz)...)
	out = append(out, s.ChunkBrushableBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.ChunkCommandStructureJigsawSpawnerBlockEntitiesNBT(dim, cx, cz)...)
	return out
}

// UnloadChunkBlockEntities extracts and removes all runtime block entities in
// chunk (cx, cz) of dimension, returning their `block_entities` NBT compounds.
func (s *Server) UnloadChunkBlockEntities(dimension string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	dim := world.NormalizeDimension(dimension)
	out := s.ChunkSignAndLecternBlockEntitiesNBT(dim, cx, cz)
	out = append(out, s.ChunkBannerBlockEntitiesNBT(dim, cx, cz)...)
	out = append(out, s.UnloadChunkStorageContainers(dim, cx, cz)...)
	out = append(out, s.UnloadChunkBeehiveBlockEntities(dim, cx, cz)...)
	out = append(out, s.UnloadChunkHoppers(dim, cx, cz)...)
	out = append(out, s.UnloadChunkDispensers(dim, cx, cz)...)
	out = append(out, s.ChunkFurnaceBlockEntitiesNBT(dim, cx, cz)...)
	if dim == world.DimensionOverworld {
		_ = s.UnloadChunkFurnaces(cx, cz)
	}
	out = append(out, s.UnloadChunkCampfires(dim, cx, cz)...)
	out = append(out, s.UnloadChunkBrewingStands(dim, cx, cz)...)
	out = append(out, s.UnloadChunkCrafters(dim, cx, cz)...)
	out = append(out, s.UnloadChunkChiseledBookshelves(dim, cx, cz)...)
	out = append(out, s.UnloadChunkDecoratedPots(dim, cx, cz)...)
	out = append(out, s.UnloadChunkJukeboxes(dim, cx, cz)...)
	out = append(out, s.UnloadChunkBeacons(dim, cx, cz)...)
	out = append(out, s.UnloadChunkConduits(dim, cx, cz)...)
	out = append(out, s.UnloadChunkSculk(dim, cx, cz)...)
	out = append(out, s.UnloadChunkCopperBlockEntities(dim, cx, cz)...)
	out = append(out, s.UnloadChunkBells(dim, cx, cz)...)
	out = append(out, s.UnloadChunkTrialSpawnersAndVaults(dim, cx, cz)...)
	out = append(out, s.UnloadChunkBrushableBlocks(dim, cx, cz)...)
	out = append(out, s.UnloadChunkCommandStructureJigsawSpawnerBlockEntities(dim, cx, cz)...)
	return out
}

// LoadChunkBlockEntitiesNBT restores all block entities from a chunk's
// `block_entities` NBT list.
func (s *Server) LoadChunkBlockEntitiesNBT(dimension string, list nbt.List) {
	if s == nil {
		return
	}
	dim := world.NormalizeDimension(dimension)
	s.LoadChunkSignAndLecternBlockEntitiesNBT(dim, list)
	s.LoadChunkBannerBlockEntitiesNBT(dim, list)
	s.LoadChunkBeaconBlockEntitiesNBT(dim, list)
	s.LoadChunkConduitBlockEntitiesNBT(dim, list)

	compounds := make([]*nbt.Compound, 0, len(list.Elems))
	for _, elem := range list.Elems {
		if comp, ok := elem.(*nbt.Compound); ok && comp != nil {
			compounds = append(compounds, comp)
		}
	}
	if len(compounds) == 0 {
		return
	}
	s.LoadChunkStorageBlockEntitiesNBT(dim, compounds)
	s.LoadChunkBeehiveBlockEntitiesNBT(dim, compounds)
	s.LoadChunkHopperBlockEntitiesNBT(dim, compounds)
	s.LoadChunkDispenserBlockEntitiesNBT(dim, compounds)
	s.LoadChunkFurnaceBlockEntitiesNBT(dim, compounds)
	s.LoadChunkCampfireBlockEntitiesNBT(dim, compounds)
	s.LoadChunkBrewingStandBlockEntitiesNBT(dim, compounds)
	s.LoadChunkCrafterBlockEntitiesNBT(dim, compounds)
	s.LoadChunkChiseledBookshelfBlockEntitiesNBT(dim, compounds)
	s.LoadChunkDecoratedPotBlockEntitiesNBT(dim, compounds)
	s.LoadChunkJukeboxBlockEntitiesNBT(dim, compounds)
	s.LoadChunkSculkBlockEntitiesNBT(dim, compounds)
	s.LoadChunkCopperBlockEntitiesNBT(dim, compounds)
	s.LoadChunkBellBlockEntitiesNBT(dim, compounds)
	s.ImportChunkTrialSpawnersAndVaultsNBT(dim, 0, 0, compounds)
	s.LoadChunkBrushableBlockEntitiesNBT(dim, compounds)
	s.LoadChunkCommandStructureJigsawSpawnerBlockEntitiesNBT(dim, compounds)
}

// ExportChunkRedstoneRuntimeNBT exports scheduled block/fluid ticks, piston
// runtime, and observer runtime for chunk (cx, cz) in dimension. When unload is
// true, the runtime state for (cx, cz) is also removed from memory.
func (s *Server) ExportChunkRedstoneRuntimeNBT(dimension string, cx, cz int32, unload bool) *nbt.Compound {
	if s == nil {
		return nbt.NewCompound()
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dimension))
	if cache == nil {
		return nbt.NewCompound()
	}
	if unload {
		return cache.UnloadChunkRedstoneRuntime(cx, cz)
	}
	root := nbt.NewCompound()
	cache.SaveChunkScheduledTicksToNBT(cx, cz, root)
	var pistonChunk []world.PistonRuntimeEntrySnapshot
	for _, e := range cache.ExportPistonRuntimeEntries() {
		if int32(e.X>>4) == cx && int32(e.Z>>4) == cz {
			pistonChunk = append(pistonChunk, e)
		}
	}
	var observerChunk []world.ObserverRuntimeSnapshot
	for _, e := range cache.ExportObserverRuntimeEntries() {
		if int32(e.X>>4) == cx && int32(e.Z>>4) == cz {
			observerChunk = append(observerChunk, e)
		}
	}
	root.Set("piston_runtime", world.EncodePistonRuntimeNBT(pistonChunk))
	root.Set("observer_runtime", world.EncodeObserverRuntimeNBT(observerChunk))
	return root
}

// ImportChunkRedstoneRuntimeNBT restores scheduled block/fluid ticks, piston
// runtime, and observer runtime for chunk (cx, cz) in dimension from chunkNBT,
// and recovers active transient block ticks when recoverIfMissing is true or
// block_ticks is absent.
func (s *Server) ImportChunkRedstoneRuntimeNBT(dimension string, cx, cz int32, chunkNBT *nbt.Compound, recoverIfMissing bool) int {
	if s == nil {
		return 0
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dimension))
	if cache == nil {
		return 0
	}
	if chunkNBT != nil {
		if _, hasBlockTicks := chunkNBT.Get("block_ticks"); !hasBlockTicks && recoverIfMissing {
			return cache.LoadChunkRedstoneRuntime(cx, cz, chunkNBT)
		}
		if recoverIfMissing {
			return cache.LoadChunkRedstoneRuntime(cx, cz, chunkNBT)
		}
		restored := cache.LoadChunkScheduledTicksFromNBT(cx, cz, chunkNBT)
		if prTag, ok := chunkNBT.Get("piston_runtime"); ok {
			if list, ok := prTag.(nbt.List); ok {
				restored += cache.ImportPistonRuntimeEntries(world.DecodePistonRuntimeNBT(list))
			}
		}
		if orTag, ok := chunkNBT.Get("observer_runtime"); ok {
			if list, ok := orTag.(nbt.List); ok {
				restored += cache.ImportObserverRuntimeEntries(world.DecodeObserverRuntimeNBT(list))
			}
		}
		return restored
	}
	if recoverIfMissing {
		return cache.RecoverChunkActiveBlockTicks(cx, cz)
	}
	return 0
}

// ExportChunkPersistenceNBT exports `block_ticks`, `fluid_ticks`,
// `piston_runtime`, `observer_runtime`, and `block_entities` for chunk (cx, cz)
// in dimension. When unload is true, the chunk's runtime state and block
// entities are also unloaded from memory.
func (s *Server) ExportChunkPersistenceNBT(dimension string, cx, cz int32, unload bool) *nbt.Compound {
	root := s.ExportChunkRedstoneRuntimeNBT(dimension, cx, cz, unload)
	var compounds []*nbt.Compound
	if unload {
		compounds = s.UnloadChunkBlockEntities(dimension, cx, cz)
	} else {
		compounds = s.ChunkBlockEntitiesNBT(dimension, cx, cz)
	}
	elems := make([]nbt.Tag, 0, len(compounds))
	for _, c := range compounds {
		if c != nil {
			elems = append(elems, c)
		}
	}
	root.Set("block_entities", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
	return root
}

// ImportChunkPersistenceNBT restores redstone runtime (`block_ticks`,
// `fluid_ticks`, `piston_runtime`, `observer_runtime`), active transient block
// ticks, `block_entities`, and regional-store furnaces for chunk (cx, cz) in dimension.
func (s *Server) ImportChunkPersistenceNBT(dimension string, cx, cz int32, chunkNBT *nbt.Compound) {
	if s == nil {
		return
	}
	dim := world.NormalizeDimension(dimension)
	s.ImportChunkRedstoneRuntimeNBT(dim, cx, cz, chunkNBT, true)
	loadedFurnacesFromNBT := 0
	if chunkNBT != nil {
		if beTag, ok := chunkNBT.Get("block_entities"); ok {
			if list, ok := beTag.(nbt.List); ok {
				s.LoadChunkBlockEntitiesNBT(dim, list)
				for _, elem := range list.Elems {
					if comp, ok := elem.(*nbt.Compound); ok && comp != nil {
						if idTag, ok := comp.Get("id"); ok {
							if idStr, ok := idTag.(nbt.String); ok && world.IsFurnaceBlockID(string(idStr)) {
								loadedFurnacesFromNBT++
							}
						}
					}
				}
			}
		}
	}
	if dim == world.DimensionOverworld && loadedFurnacesFromNBT == 0 {
		_ = s.ReloadChunkFurnaces(cx, cz)
	}
}

// OnChunkLoaded ensures that when chunk (cx, cz) in dimension is loaded from
// the regional store, any persisted furnaces and active transient block ticks
// are recovered.
func (s *Server) OnChunkLoaded(dimension string, cx, cz int32) {
	if s == nil {
		return
	}
	dim := world.NormalizeDimension(dimension)
	if cache := s.DimensionChunks(dim); cache != nil {
		cache.RecoverChunkActiveBlockTicks(cx, cz)
	}
	if dim == world.DimensionOverworld {
		_ = s.ReloadChunkFurnaces(cx, cz)
	}
	_ = s.ReloadChunkStorageContainers(dim, cx, cz)
	_ = s.ReloadChunkBeehives(dim, cx, cz)
	_ = s.ReloadChunkShowcaseBlockEntities(dim, cx, cz)
}

// TickCauldrons steps cauldron fire extinguishing, lava cauldron contact damage,
// and precipitation/dripstone filling around connected players for one server tick.
func (s *Server) TickCauldrons(rng *rand.Rand) {
	if s == nil {
		return
	}
	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	nPlayers := len(s.players)
	if nPlayers == 0 {
		s.playersMu.RUnlock()
		return
	}
	var players []*PlayerSession
	if nPlayers <= len(playerBuf) {
		players = playerBuf[:0]
	} else {
		players = make([]*PlayerSession, 0, nPlayers)
	}
	for _, p := range s.players {
		players = append(players, p)
	}
	s.playersMu.RUnlock()

	var pooledRNG *rand.Rand
	defer func() {
		if pooledRNG != nil {
			putTickRand(pooledRNG)
		}
	}()

	raining := s.IsRaining()
	var colBuf [17]uint16
	for _, p := range players {
		if p == nil || p.IsDead() {
			continue
		}
		if ft := s.PlayerFireTicks(p); ft > 0 {
			s.SetPlayerFireTicks(p, ft-1)
		}
		dim := fastNormalizeDim(p.Dimension())
		cache := s.dimensionChunksFast(dim)
		if cache == nil {
			continue
		}
		p.mu.RLock()
		px, py, pz := p.position[0], p.position[1], p.position[2]
		p.mu.RUnlock()
		bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
		if feetState := cache.GetBlock(bx, by, bz); feetState != world.StateAir && IsCauldronBlock(feetState) {
			s.HandlePlayerInsideCauldron(p, bx, by, bz, false)
		}

		if rng == nil {
			gameTime, _ := s.WorldTime()
			pooledRNG = getTickRand(gameTime + 0x5CA01D)
			rng = pooledRNG
		}

		// Sample one random column in the player's chunk for precipitation & dripstone cauldron filling.
		cx := (bx >> 4) << 4
		cz := (bz >> 4) << 4
		rx := cx + rng.Intn(16)
		rz := cz + rng.Intn(16)
		minY := by - 8
		if minY < world.MinY {
			minY = world.MinY
		}
		maxY := by + 8
		if maxY > BeaconDefaultMaxBuild {
			maxY = BeaconDefaultMaxBuild
		}
		loY, hiY := cache.GetColumnBlocks(rx, rz, minY, maxY, colBuf[:])
		for cy := hiY; cy >= loY; cy-- {
			st := colBuf[cy-loY]
			if st == world.StateAir || !IsCauldronBlock(st) {
				continue
			}
			if raining && dim == world.DimensionOverworld {
				s.TryFillCauldronFromPrecipitation(dim, rx, cy, rz, "rain", rng, false)
			}
			s.TryFillCauldronFromDripstone(dim, rx, cy, rz, rng, false)
		}
	}
}

// RecordCauldronInteractionStat awards the vanilla custom statistic and item-used
// statistic after a successful player right-click interaction with a cauldron.
func (s *Server) RecordCauldronInteractionStat(session *PlayerSession, prevItem string, prevHasDyed bool, prevState uint16) {
	if s == nil || session == nil || prevItem == "" {
		return
	}
	itemName := canonicalBeaconResource(prevItem)
	s.RecordItemUsed(session, itemName, 1)
	switch itemName {
	case "minecraft:water_bucket", "minecraft:lava_bucket", "minecraft:powder_snow_bucket", "minecraft:potion":
		s.AwardCustomStat(session, StatFillCauldron, 1)
	case "minecraft:bucket", "minecraft:glass_bottle":
		s.AwardCustomStat(session, StatUseCauldron, 1)
	default:
		if IsDyeableLeatherItem(itemName) && prevHasDyed {
			s.AwardCustomStat(session, StatCleanArmor, 1)
		} else if IsBannerItem(itemName) {
			s.AwardCustomStat(session, StatCleanBanner, 1)
		} else if IsDyedShulkerBoxItem(itemName) {
			s.AwardCustomStat(session, StatCleanShulkerBox, 1)
		}
	}
}

// TickSculk advances all tracked sculk sensors, calibrated sculk sensors,
// sculk shriekers, sculk catalysts, and player Warden warning trackers by 1 tick.
func (s *Server) TickSculk(_ ...int64) {
	if s == nil {
		return
	}
	s.TickAllSculk()
}

// OnSculkBlockPlaced registers or updates sculk block state and adjacent comparators
// when a sculk sensor, calibrated sculk sensor, sculk shrieker, or sculk catalyst is placed.
func (s *Server) OnSculkBlockPlaced(dim string, x, y, z int, state uint16) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	switch {
	case IsSculkSensorBlock(state):
		phase, power, _, calibrated, _, _ := ParseSculkSensorState(state)
		be := &SculkSensorBlockEntity{
			Dimension:  normDim,
			X:          x,
			Y:          y,
			Z:          z,
			Calibrated: calibrated,
			Phase:      phase,
			Power:      power,
			Listener:   world.NewVibrationSystemData(),
		}
		st := s.sculkState()
		st.mu.Lock()
		s.ensureSculkLoadedLocked(st)
		st.sensors[makeBrewingKey(normDim, x, y, z)] = be
		st.mu.Unlock()
		if cache != nil {
			pushSensorToWorldCache(cache, be)
			res := cache.UpdateComparatorsAround(x, y, z)
			if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
				s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
			}
		}
		_ = s.SaveSculk()
	case IsSculkShriekerBlock(state):
		canSummon, _, _, _ := ParseSculkShriekerState(state)
		be := &SculkShriekerBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			CanSummon: canSummon,
			Listener:  world.NewVibrationSystemData(),
		}
		st := s.sculkState()
		st.mu.Lock()
		s.ensureSculkLoadedLocked(st)
		st.shriekers[makeBrewingKey(normDim, x, y, z)] = be
		st.mu.Unlock()
		if cache != nil {
			pushShriekerToWorldCache(cache, be)
		}
		_ = s.SaveSculk()
	case IsSculkCatalystBlock(state):
		be := &SculkCatalystBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
		}
		st := s.sculkState()
		st.mu.Lock()
		s.ensureSculkLoadedLocked(st)
		st.catalysts[makeBrewingKey(normDim, x, y, z)] = be
		st.mu.Unlock()
		if cache != nil {
			pushCatalystToWorldCache(cache, be)
		}
		_ = s.SaveSculk()
	}
}

// OnSculkBlockBroken cleans up sculk block entity state and updates adjacent comparators
// when a sculk sensor, calibrated sculk sensor, sculk shrieker, or sculk catalyst is broken.
func (s *Server) OnSculkBlockBroken(dim string, x, y, z int, oldState uint16) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	key := makeBrewingKey(normDim, x, y, z)
	switch {
	case IsSculkSensorBlock(oldState):
		st := s.sculkState()
		st.mu.Lock()
		s.ensureSculkLoadedLocked(st)
		delete(st.sensors, key)
		st.mu.Unlock()
		if cache := s.DimensionChunks(normDim); cache != nil {
			cache.DeleteWorldSculkSensorState(x, y, z)
			res := cache.UpdateComparatorsAround(x, y, z)
			if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
				s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
			}
		}
		_ = s.SaveSculk()
	case IsSculkShriekerBlock(oldState):
		s.OnBreakSculkShriekerAt(normDim, x, y, z, oldState)
	case IsSculkCatalystBlock(oldState):
		st := s.sculkState()
		st.mu.Lock()
		s.ensureSculkLoadedLocked(st)
		delete(st.catalysts, key)
		st.mu.Unlock()
		if cache := s.DimensionChunks(normDim); cache != nil {
			cache.DeleteWorldSculkCatalystState(x, y, z)
		}
		_ = s.SaveSculk()
	}
}

// EmitPlayerBlockVibration dispatches a block-related vibration (e.g., GameEventBlockPlace,
// GameEventBlockDestroy, GameEventBlockActivate, GameEventBlockDeactivate) caused by session.
func (s *Server) EmitPlayerBlockVibration(session *PlayerSession, event, dim string, x, y, z int, blockOrItemID string) int {
	if s == nil {
		return 0
	}
	var sneaking bool
	if session != nil {
		sneaking = session.IsSneaking()
		if dim == "" {
			dim = session.Dimension()
		}
	}
	return s.EmitVibration(VibrationEvent{
		Dimension:     world.NormalizeDimension(dim),
		Type:          event,
		X:             float64(x) + 0.5,
		Y:             float64(y) + 0.5,
		Z:             float64(z) + 0.5,
		Player:        session,
		Sneaking:      sneaking,
		BlockOrItemID: blockOrItemID,
	})
}

// EmitPlayerMovementVibration dispatches a movement vibration (GameEventStep,
// GameEventHitGround, GameEventSwim) for session at (x, y, z), respecting sneaking dampening.
func (s *Server) EmitPlayerMovementVibration(session *PlayerSession, event string, x, y, z float64) int {
	if s == nil || session == nil {
		return 0
	}
	session.mu.RLock()
	gm := session.gameMode
	health := session.health
	session.mu.RUnlock()
	if gm == GameModeSpectator || health <= 0 {
		return 0
	}
	return s.EmitVibration(VibrationEvent{
		Dimension: fastNormalizeDim(session.Dimension()),
		Type:      event,
		X:         x,
		Y:         y,
		Z:         z,
		Player:    session,
		Sneaking:  session.IsSneaking(),
	})
}

// HandlePlayerStepOnSculkShrieker triggers any sculk_shrieker block directly at or
// beneath the player's feet at (x, y, z).
func (s *Server) HandlePlayerStepOnSculkShrieker(session *PlayerSession, x, y, z float64) bool {
	if s == nil || session == nil || session.IsSneaking() {
		return false
	}
	session.mu.RLock()
	gm := session.gameMode
	health := session.health
	session.mu.RUnlock()
	if gm == GameModeSpectator || health <= 0 {
		return false
	}
	cache := s.dimensionChunksFast(fastNormalizeDim(session.Dimension()))
	if cache == nil {
		return false
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	if st := cache.GetBlock(bx, by, bz); st != world.StateAir && IsSculkShriekerBlock(st) {
		return s.StepOnSculkShrieker(session, bx, by, bz)
	}
	if by > world.MinY {
		if st := cache.GetBlock(bx, by-1, bz); st != world.StateAir && IsSculkShriekerBlock(st) {
			return s.StepOnSculkShrieker(session, bx, by-1, bz)
		}
	}
	return false
}

// IsBlockActivatedState reports whether a redstone-interactive block state (door,
// trapdoor, fence gate, button, lever, or pressure plate) is in its open/powered state.
func IsBlockActivatedState(state uint16) bool {
	_, props, ok := world.BlockStateProperties(state)
	if !ok {
		return false
	}
	if props["open"] == "true" || props["powered"] == "true" {
		return true
	}
	if p, ok := props["power"]; ok && p != "" && p != "0" {
		return true
	}
	return false
}

// SaveWardenFile persists all active Wardens to <WorldDir>/data/wardens.dat.
func (s *Server) SaveWardenFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	dir := filepath.Join(s.cfg.WorldDir, "data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	wardens := s.ActiveWardens()
	elems := make([]nbt.Tag, 0, len(wardens))
	for _, w := range wardens {
		if w.Health <= 0 {
			continue
		}
		c := nbt.NewCompound().
			Set("Dimension", nbt.String(world.NormalizeDimension(w.Dimension))).
			Set("X", nbt.Double(w.X)).
			Set("Y", nbt.Double(w.Y)).
			Set("Z", nbt.Double(w.Z)).
			Set("Yaw", nbt.Float(w.Yaw)).
			Set("Health", nbt.Float(w.Health)).
			Set("Phase", nbt.Byte(int8(w.Phase))).
			Set("Pose", nbt.Byte(int8(w.Pose))).
			Set("PhaseTicks", nbt.Int(int32(w.PhaseTicks))).
			Set("TicksWithoutAnger", nbt.Int(int32(w.TicksWithoutAnger)))
		elems = append(elems, c)
	}
	root := nbt.NewCompound().Set("Wardens", nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	})
	return writeFileAtomic(filepath.Join(dir, "wardens.dat"), nbt.Marshal(root), 0o644)
}

// LoadWardenFile restores saved Wardens from <WorldDir>/data/wardens.dat.
func (s *Server) LoadWardenFile() error {
	if s == nil || s.cfg.WorldDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.WorldDir, "data", "wardens.dat"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	rootTag, err := nbt.Unmarshal(raw)
	if err != nil || rootTag == nil {
		return err
	}
	root, ok := rootTag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}
	listTag, ok := root.Get("Wardens")
	if !ok {
		return nil
	}
	list, ok := listTag.(nbt.List)
	if !ok {
		return nil
	}
	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok || comp == nil {
			continue
		}
		dim := world.DimensionOverworld
		if dt, ok := comp.Get("Dimension"); ok {
			if ds, ok := dt.(nbt.String); ok && string(ds) != "" {
				dim = world.NormalizeDimension(string(ds))
			}
		}
		var x, y, z float64
		if xt, ok := comp.Get("X"); ok {
			if xd, ok := xt.(nbt.Double); ok {
				x = float64(xd)
			}
		}
		if yt, ok := comp.Get("Y"); ok {
			if yd, ok := yt.(nbt.Double); ok {
				y = float64(yd)
			}
		}
		if zt, ok := comp.Get("Z"); ok {
			if zd, ok := zt.(nbt.Double); ok {
				z = float64(zd)
			}
		}
		id, err := s.SpawnWarden(dim, x, y, z, false)
		if err != nil || id == 0 {
			continue
		}
		mgr := s.wardenManager()
		mgr.mu.Lock()
		if st := mgr.wardens[id]; st != nil {
			if ht, ok := comp.Get("Health"); ok {
				if hf, ok := ht.(nbt.Float); ok && hf > 0 {
					st.Health = float32(hf)
				}
			}
			if ywt, ok := comp.Get("Yaw"); ok {
				if ywf, ok := ywt.(nbt.Float); ok {
					st.Yaw = float32(ywf)
				}
			}
			if pt, ok := comp.Get("Phase"); ok {
				if pb, ok := pt.(nbt.Byte); ok {
					st.Phase = WardenPhase(uint8(pb))
				}
			}
			if pst, ok := comp.Get("Pose"); ok {
				if psb, ok := pst.(nbt.Byte); ok {
					st.Pose = byte(psb)
				}
			}
			if ptt, ok := comp.Get("PhaseTicks"); ok {
				if pti, ok := ptt.(nbt.Int); ok {
					st.PhaseTicks = int(pti)
				}
			}
			if twt, ok := comp.Get("TicksWithoutAnger"); ok {
				if twi, ok := twt.(nbt.Int); ok {
					st.TicksWithoutAnger = int(twi)
				}
			}
		}
		mgr.mu.Unlock()
	}
	return nil
}

// TickDimensionBlockUpdates advances scheduled block updates and falling blocks
// in dim by one game tick, broadcasts block/light changes, and processes any
// falling anvil landings via ProcessFallingBlockLandings.
func (s *Server) TickDimensionBlockUpdates(dim string) world.BlockUpdateResult {
	if s == nil {
		return world.BlockUpdateResult{}
	}
	normDim := fastNormalizeDim(dim)
	cache := s.dimensionChunksFast(normDim)
	if cache == nil {
		return world.BlockUpdateResult{}
	}
	return s.tickDimensionBlockUpdatesWithCache(normDim, cache)
}

func (s *Server) tickDimensionBlockUpdatesWithCache(normDim string, cache *world.Cache) world.BlockUpdateResult {
	res := cache.TickBlockUpdates()
	if len(res.EntityPushUps) > 0 {
		s.ApplyEntityPushUps(normDim, res.EntityPushUps)
	}
	if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
	}
	var suppressedDrops map[int]bool
	if len(res.Landings) > 0 {
		suppressedDrops = s.ProcessFallingBlockLandingsWithDrops(normDim, res.Landings, res.Drops, nil)
	}
	if len(res.Drops) > 0 {
		tileDrops := s.DoTileDrops()
		for i, d := range res.Drops {
			if suppressedDrops[i] || d.Stack.IsEmpty() {
				continue
			}
			// Non-entity block-break drops (e.g. scaffolding cascade, fluid wash) obey doTileDrops;
			// FallingBlockEntity drops are already gated by doEntityDrops in ProcessFallingBlockLandingsWithDrops.
			isEntityDrop := false
			for _, l := range res.Landings {
				if l.DroppedItemIndex == i {
					isEntityDrop = true
					break
				}
			}
			if !isEntityDrop && !tileDrops {
				continue
			}
			s.SpawnItemEntityInDimension(normDim, float64(d.Pos.X)+0.5, float64(d.Pos.Y)+0.5, float64(d.Pos.Z)+0.5, d.Stack)
		}
	}
	return res
}

// TickAllBlockUpdates advances scheduled block updates and falling block landings
// across all initialized dimensions.
func (s *Server) TickAllBlockUpdates() {
	if s == nil {
		return
	}
	ds := s.dimState()
	ds.mu.Lock()
	ovCache := ds.caches[world.DimensionOverworld]
	nethCache := ds.caches[world.DimensionNether]
	endCache := ds.caches[world.DimensionEnd]
	ds.mu.Unlock()

	if ovCache == nil {
		ovCache = s.dimensionChunksFast(world.DimensionOverworld)
	} else {
		ovCache.SetDimensionType(world.OverworldDimensionType)
	}
	if ovCache != nil {
		s.tickDimensionBlockUpdatesWithCache(world.DimensionOverworld, ovCache)
		s.tickDimensionRandomBlocksWithCache(world.DimensionOverworld, ovCache, nil)
	}
	if nethCache != nil {
		s.tickDimensionBlockUpdatesWithCache(world.DimensionNether, nethCache)
		s.tickDimensionRandomBlocksWithCache(world.DimensionNether, nethCache, nil)
	}
	if endCache != nil {
		s.tickDimensionBlockUpdatesWithCache(world.DimensionEnd, endCache)
		s.tickDimensionRandomBlocksWithCache(world.DimensionEnd, endCache, nil)
	}
}

// RandomTickBlockAtInDimension dispatches a random block tick at (dimension, x, y, z)
// to copper oxidation, vine/hanging-flora growth, or snow/ice/frosted-ice melting.
func (s *Server) RandomTickBlockAtInDimension(dimension string, x, y, z int, rng *rand.Rand) bool {
	if s == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return false
	}
	normDim := fastNormalizeDim(dimension)
	cache := s.dimensionChunksFast(normDim)
	if cache == nil {
		return false
	}
	return s.randomTickBlockAtWithCache(normDim, cache, x, y, z, rng)
}

func (s *Server) randomTickBlockAtWithCache(normDim string, cache *world.Cache, x, y, z int, rng *rand.Rand) bool {
	if y < world.MinY || y >= world.MinY+world.WorldHeight {
		return false
	}
	state := cache.GetBlock(x, y, z)
	if state == world.StateAir {
		return false
	}
	name := world.BlockName(state)
	if _, stage, waxed, ok := world.ClassifyCopperBlockName(name); ok && !waxed && stage < world.CopperStageOxidized {
		return s.RandomTickCopperBlockAt(normDim, x, y, z)
	}
	switch name {
	case "minecraft:vine", "minecraft:cave_vines", "minecraft:weeping_vines", "minecraft:twisting_vines":
		return s.RandomTickVinesAndFloraInDimension(normDim, x, y, z, rng)
	case "minecraft:snow", "minecraft:ice", "minecraft:frosted_ice":
		return s.RandomTickSnowOrIceInDimension(normDim, x, y, z, rng)
	}
	if world.IsRandomTickableBlock(state) {
		upd := cache.RandomTickBlockWithRNG(x, y, z, rng)
		if len(upd.EntityPushUps) > 0 {
			s.ApplyEntityPushUps(normDim, upd.EntityPushUps)
		}
		if len(upd.Changes) > 0 || len(upd.LightChanged) > 0 {
			s.broadcastDimensionBlockChanges(normDim, cache, upd.Changes, upd.LightChanged)
		}
		return len(upd.Changes) > 0
	}
	return false
}

// TickDimensionRandomBlocks samples random blocks near connected players in dim
// for copper oxidation, vine/hanging-flora growth, and snow/ice/frosted-ice melting.
func (s *Server) TickDimensionRandomBlocks(dim string, rng *rand.Rand) {
	if s == nil {
		return
	}
	normDim := fastNormalizeDim(dim)
	cache := s.dimensionChunksFast(normDim)
	if cache == nil {
		return
	}
	s.tickDimensionRandomBlocksWithCache(normDim, cache, rng)
}

func (s *Server) tickDimensionRandomBlocksWithCache(normDim string, cache *world.Cache, rng *rand.Rand) {
	speed := cache.RandomTickSpeed()
	if speed <= 0 {
		return
	}
	var playerBuf [32]*PlayerSession
	s.playersMu.RLock()
	nPlayers := len(s.players)
	if nPlayers == 0 {
		s.playersMu.RUnlock()
		return
	}
	var players []*PlayerSession
	if nPlayers <= len(playerBuf) {
		players = playerBuf[:0]
	} else {
		players = make([]*PlayerSession, 0, nPlayers)
	}
	for _, p := range s.players {
		players = append(players, p)
	}
	s.playersMu.RUnlock()

	var pooledRNG *rand.Rand
	defer func() {
		if pooledRNG != nil {
			putTickRand(pooledRNG)
		}
	}()

	for _, p := range players {
		if p == nil || p.IsDead() {
			continue
		}
		if fastNormalizeDim(p.Dimension()) != normDim {
			continue
		}
		if rng == nil {
			gt, _ := s.WorldTime()
			pooledRNG = getTickRand(gt + 0xC099E2)
			rng = pooledRNG
		}
		p.mu.RLock()
		px, py, pz := p.position[0], p.position[1], p.position[2]
		p.mu.RUnlock()
		bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
		cx := (bx >> 4) << 4
		cz := (bz >> 4) << 4
		baseY := (by >> 4) << 4
		for i := 0; i < speed; i++ {
			rx := cx + rng.Intn(16)
			ry := baseY + rng.Intn(16)
			rz := cz + rng.Intn(16)
			s.randomTickBlockAtWithCache(normDim, cache, rx, ry, rz, rng)
		}
	}
}
