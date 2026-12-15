package server

import (
	"os"
	"path/filepath"
	"sort"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/registry"
	"regionio/internal/server/persistence"
	"regionio/internal/world"
)

// JukeboxEndPaddingTicks is the vanilla 20-tick (1 second) padding added after
// floor/ceil(length_in_seconds * 20) before JukeboxSong.hasFinished returns true.
const (
	JukeboxEndPaddingTicks = persistence.JukeboxEndPaddingTicks

	// BlockEntityTypeJukebox is BuiltInRegistries.BLOCK_ENTITY_TYPE index 4 ("minecraft:jukebox").
	BlockEntityTypeJukebox = persistence.BlockEntityTypeJukebox

	// GameEventJukeboxStopPlay is the vanilla GameEvent ID emitted when a jukebox stops playing.
	GameEventJukeboxStopPlay = persistence.GameEventJukeboxStopPlay
)

// JukeboxBlockState returns the vanilla 26.1.2 block state ID for
// minecraft:jukebox[has_record=true] or minecraft:jukebox[has_record=false].
func JukeboxBlockState(hasRecord bool) uint16 {
	return persistence.JukeboxBlockState(hasRecord)
}

// JukeboxSongDef describes one vanilla 26.1.2 minecraft:jukebox_song entry and
// its corresponding music disc item.
type JukeboxSongDef = persistence.JukeboxSongDef

// AllJukeboxSongs returns a copy of all 21 vanilla 26.1.2 jukebox song definitions.
func AllJukeboxSongs() []JukeboxSongDef {
	return persistence.AllJukeboxSongs()
}

// JukeboxSongForItem looks up the jukebox song played by the given music disc
// item identifier (e.g. "minecraft:music_disc_pigstep" or "music_disc_pigstep").
func JukeboxSongForItem(itemID string) (JukeboxSongDef, bool) {
	return persistence.JukeboxSongForItem(itemID)
}

// JukeboxSongByID looks up a jukebox song definition by its song registry ID
// (e.g. "minecraft:pigstep" or "pigstep").
func JukeboxSongByID(songID string) (JukeboxSongDef, bool) {
	return persistence.JukeboxSongByID(songID)
}

// IsMusicDiscItem reports whether stack is a valid 26.1.2 jukebox_playable music disc.
func IsMusicDiscItem(stack world.ItemStack) bool {
	return persistence.IsMusicDiscItem(stack)
}

// IsJukeboxBlock reports whether state is a minecraft:jukebox block state.
func IsJukeboxBlock(state uint16) bool {
	return persistence.IsJukeboxBlock(state)
}

// JukeboxStateWithRecord returns the minecraft:jukebox block state for hasRecord.
func JukeboxStateWithRecord(state uint16, hasRecord bool) uint16 {
	return persistence.JukeboxStateWithRecord(state, hasRecord)
}

// JukeboxBlockEntity represents a runtime and persisted minecraft:jukebox block entity.
type JukeboxBlockEntity = persistence.JukeboxBlockEntity

// JukeboxBlockEntityFromNBT decodes a JukeboxBlockEntity from a vanilla
// block_entities NBT compound.
func JukeboxBlockEntityFromNBT(comp *nbt.Compound) (*JukeboxBlockEntity, error) {
	// Ensure item IDs are registered before resolving named stack.
	_ = DefaultRecipeBook()
	return persistence.JukeboxBlockEntityFromNBT(comp)
}

// --- Server Jukebox Store ---

type serverJukeboxStore struct {
	mu         sync.RWMutex
	loadedDisk bool
	jukeboxes  map[blockPosDimKey]*JukeboxBlockEntity
}

func (s *Server) jukeboxStore() *serverJukeboxStore {
	if s == nil {
		return &serverJukeboxStore{
			jukeboxes: make(map[blockPosDimKey]*JukeboxBlockEntity),
		}
	}
	res := loadOrInitCore(&s.blockEntities.jukeboxes, func() *serverJukeboxStore {
		return &serverJukeboxStore{
			jukeboxes: make(map[blockPosDimKey]*JukeboxBlockEntity),
		}
	})
	res.mu.Lock()
	s.ensureJukeboxesLoadedLocked(res)
	res.mu.Unlock()
	return res
}

func (s *Server) jukeboxSidecarPath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "region", "jukeboxes.nbt")
}

func (s *Server) ensureJukeboxesLoadedLocked(st *serverJukeboxStore) {
	if st.loadedDisk {
		return
	}
	st.loadedDisk = true
	path := s.jukeboxSidecarPath()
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
	listTag, ok := root.Get("Jukeboxes")
	if !ok {
		return
	}
	var elems []nbt.Tag
	switch v := listTag.(type) {
	case nbt.List:
		elems = v.Elems
	case *nbt.List:
		if v != nil {
			elems = v.Elems
		}
	}
	for _, el := range elems {
		comp, ok := el.(*nbt.Compound)
		if !ok {
			continue
		}
		jb, err := JukeboxBlockEntityFromNBT(comp)
		if err != nil || jb == nil || !jb.HasRecord() {
			continue
		}
		key := blockPosDimKey{dim: jb.Dimension, x: jb.X, y: jb.Y, z: jb.Z}
		if _, exists := st.jukeboxes[key]; !exists {
			st.jukeboxes[key] = jb
		}
	}
}

// SaveJukeboxes persists all non-empty jukebox block entities to
// <WorldDir>/region/jukeboxes.nbt when WorldDir is configured.
func (s *Server) SaveJukeboxes() error {
	if s == nil {
		return nil
	}
	path := s.jukeboxSidecarPath()
	if path == "" {
		return nil
	}
	st := s.jukeboxStore()
	st.mu.RLock()
	keys := make([]blockPosDimKey, 0, len(st.jukeboxes))
	for k, jb := range st.jukeboxes {
		if jb != nil && jb.HasRecord() {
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
		comp := st.jukeboxes[k].ToNBT()
		if k.dim != "" && k.dim != world.DimensionOverworld {
			comp.Set("dimension", nbt.String(k.dim))
		}
		elems = append(elems, comp)
	}
	st.mu.RUnlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	root := nbt.NewCompound()
	root.Set("Jukeboxes", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
	return writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644)
}

func (s *Server) syncLoadedJukeboxBlockState(jb *JukeboxBlockEntity) {
	if s == nil || jb == nil {
		return
	}
	cache := s.BindNoteBlockAndJukeboxRedstone(jb.Dimension)
	if cache == nil {
		return
	}
	curState := cache.GetBlock(jb.X, jb.Y, jb.Z)
	if IsJukeboxBlock(curState) {
		targetState := JukeboxBlockState(jb.HasRecord())
		if curState != targetState {
			_, _ = cache.ApplyBlockWithUpdates(jb.X, jb.Y, jb.Z, targetState)
		}
	}
	_ = cache.UpdateNeighbors(jb.X, jb.Y, jb.Z)
	_ = cache.UpdateComparatorsAround(jb.X, jb.Y, jb.Z)
}

// LoadJukeboxes reloads jukebox block entities from .mca and <WorldDir>/region/jukeboxes.nbt.
func (s *Server) LoadJukeboxes() error {
	if s == nil {
		return nil
	}
	_ = s.LoadShowcaseBlockEntitiesFromStore()
	st := s.jukeboxStore()
	st.mu.Lock()
	if path := s.jukeboxSidecarPath(); path != "" {
		if _, err := os.Stat(path); err == nil {
			st.loadedDisk = false
			s.ensureJukeboxesLoadedLocked(st)
		}
	}
	loaded := make([]*JukeboxBlockEntity, 0, len(st.jukeboxes))
	for _, jb := range st.jukeboxes {
		if jb != nil {
			loaded = append(loaded, jb.Clone())
		}
	}
	st.mu.Unlock()
	for _, jb := range loaded {
		s.syncLoadedJukeboxBlockState(jb)
	}
	return nil
}

// ChunkJukeboxBlockEntitiesNBT returns NBT compounds for all jukeboxes in chunk (cx, cz) of dim.
func (s *Server) ChunkJukeboxBlockEntitiesNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	st := s.jukeboxStore()
	st.mu.RLock()
	var out []*nbt.Compound
	for k, jb := range st.jukeboxes {
		if jb == nil || !jb.HasRecord() || k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			out = append(out, jb.ToNBT())
		}
	}
	st.mu.RUnlock()
	return out
}

// UnloadChunkJukeboxes removes all jukeboxes in chunk (cx, cz) of dim from runtime memory
// and returns their serialized NBT compounds.
func (s *Server) UnloadChunkJukeboxes(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	st := s.jukeboxStore()
	st.mu.Lock()
	var out []*nbt.Compound
	for k, jb := range st.jukeboxes {
		if k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			if jb != nil && jb.HasRecord() {
				out = append(out, jb.ToNBT())
			}
			delete(st.jukeboxes, k)
		}
	}
	st.mu.Unlock()
	return out
}

// LoadChunkJukeboxBlockEntitiesNBT loads jukebox block entities from a chunk's block_entities NBT list.
func (s *Server) LoadChunkJukeboxBlockEntitiesNBT(dim string, list []*nbt.Compound) int {
	if s == nil || len(list) == 0 {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	st := s.jukeboxStore()
	count := 0
	var loaded []*JukeboxBlockEntity
	st.mu.Lock()
	for _, comp := range list {
		jb, err := JukeboxBlockEntityFromNBT(comp)
		if err != nil || jb == nil || !jb.HasRecord() {
			continue
		}
		jb.Dimension = normDim
		key := blockPosDimKey{dim: normDim, x: jb.X, y: jb.Y, z: jb.Z}
		st.jukeboxes[key] = jb
		loaded = append(loaded, jb.Clone())
		count++
	}
	st.mu.Unlock()
	for _, jb := range loaded {
		s.syncLoadedJukeboxBlockState(jb)
	}
	return count
}

// GetJukeboxAt returns a copy of the JukeboxBlockEntity at (dimension, x, y, z), if present.
func (s *Server) GetJukeboxAt(dimension string, x, y, z int) (*JukeboxBlockEntity, bool) {
	if s == nil {
		return nil, false
	}
	key := blockPosDimKey{dim: world.NormalizeDimension(dimension), x: x, y: y, z: z}
	st := s.jukeboxStore()
	st.mu.RLock()
	jb := st.jukeboxes[key].Clone()
	st.mu.RUnlock()
	if jb == nil {
		return nil, false
	}
	return jb, true
}

// SetJukeboxAt stores or updates the JukeboxBlockEntity at (jb.Dimension, jb.X, jb.Y, jb.Z).
func (s *Server) SetJukeboxAt(jb *JukeboxBlockEntity) {
	if s == nil || jb == nil {
		return
	}
	cp := jb.Clone()
	cp.Dimension = world.NormalizeDimension(cp.Dimension)
	key := blockPosDimKey{dim: cp.Dimension, x: cp.X, y: cp.Y, z: cp.Z}
	st := s.jukeboxStore()
	st.mu.Lock()
	if !cp.HasRecord() {
		delete(st.jukeboxes, key)
	} else {
		st.jukeboxes[key] = cp
	}
	st.mu.Unlock()
	s.syncShowcaseChunkInMemory(cp.Dimension, cp.X, cp.Z)
}

// JukeboxComparatorSignalAt returns the redstone comparator signal (1..15) for
// the jukebox at (dimension, x, y, z), or 0 if empty.
func (s *Server) JukeboxComparatorSignalAt(dimension string, x, y, z int) int {
	jb, ok := s.GetJukeboxAt(dimension, x, y, z)
	if !ok || jb == nil {
		return 0
	}
	return jb.ComparatorSignal()
}

// JukeboxRedstoneSignalAt returns the direct redstone power (15 while playing,
// 0 when stopped/finished/empty) emitted by a jukebox at (dimension, x, y, z).
func (s *Server) JukeboxRedstoneSignalAt(dimension string, x, y, z int) int {
	jb, ok := s.GetJukeboxAt(dimension, x, y, z)
	if !ok || jb == nil {
		return 0
	}
	return jb.RedstoneSignal()
}

// InsertJukeboxDisc inserts a music disc into an empty jukebox at (dimension, x, y, z),
// starts song playback, sets has_record=true, broadcasts LevelEvent 1010, and
// updates adjacent redstone and comparators.
func (s *Server) InsertJukeboxDisc(dimension string, x, y, z int, disc world.ItemStack) (bool, world.BlockUpdateResult) {
	var res world.BlockUpdateResult
	if s == nil || !IsMusicDiscItem(disc) {
		return false, res
	}
	dim := world.NormalizeDimension(dimension)
	song, ok := JukeboxSongForItem(disc.ResolvedID())
	if !ok {
		return false, res
	}

	cache := s.BindNoteBlockAndJukeboxRedstone(dim)
	if cache != nil {
		curState := cache.GetBlock(x, y, z)
		if curState != world.StateAir && !IsJukeboxBlock(curState) {
			return false, res
		}
	}

	key := blockPosDimKey{dim: dim, x: x, y: y, z: z}
	st := s.jukeboxStore()
	st.mu.Lock()
	if existing := st.jukeboxes[key]; existing != nil && existing.HasRecord() {
		st.mu.Unlock()
		return false, res
	}
	jb := &JukeboxBlockEntity{
		Dimension:             dim,
		X:                     x,
		Y:                     y,
		Z:                     z,
		RecordItem:            world.NewNamedItemStack(disc.ResolvedID(), 1),
		TicksSinceSongStarted: 0,
		Playing:               true,
	}
	st.jukeboxes[key] = jb
	st.mu.Unlock()

	if cache != nil {
		trueState := JukeboxBlockState(true)
		_, res = cache.ApplyBlockWithUpdates(x, y, z, trueState)
		nbRes := cache.UpdateNeighbors(x, y, z)
		res.Changes = append(res.Changes, nbRes.Changes...)
		compRes := cache.UpdateComparatorsAround(x, y, z)
		res.Changes = append(res.Changes, compRes.Changes...)
		s.broadcastBlockUpdateInDim(dim, x, y, z, trueState)
		for _, ch := range res.Changes {
			s.broadcastBlockUpdateInDim(dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
		}
	}

	// Broadcast LevelEvent 1010 (PLAY_JUKEBOX_SONG) with the jukebox_song registry index.
	songIdx := song.RegistryIndex()
	if songIdx >= 0 {
		cx := int32(x >> 4)
		cz := int32(z >> 4)
		s.BroadcastDimensionChunk(dim, cx, cz, PlayLevelEventCB,
			EncodeLevelEventPacket(LevelEventPlayJukeboxSong, x, y, z, songIdx, false))
	}

	s.BroadcastJukeboxBlockEntityData(dim, x, y, z)
	s.EmitGameEvent(dim, GameEventJukeboxPlay, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{})
	s.NotifyJukeboxPlayingForAllays(dim, x, y, z, true)
	s.notifyJukeboxParrots(dim, x, y, z)

	_ = s.SaveJukeboxes()
	return true, res
}

func (s *Server) notifyJukeboxParrots(dim string, x, y, z int) {
	if s == nil || s.entities == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	all := s.entities.AppendAll(nil)
	for i := range all {
		e := &all[i]
		if canonicalResourceName(e.TypeName) != MobTypeParrot {
			continue
		}
		if world.NormalizeDimension(e.EffectiveDimension()) != normDim {
			continue
		}
		dx := (float64(x) + 0.5) - e.X
		dy := (float64(y) + 0.5) - e.Y
		dz := (float64(z) + 0.5) - e.Z
		if dx*dx+dy*dy+dz*dz <= 36.0 {
			s.UpdateParrotDancingState(e.ID)
		}
	}
}

// EjectJukeboxDisc removes the music disc from the jukebox at (dimension, x, y, z),
// stops playback (broadcasting LevelEvent 1011), sets has_record=false, spawns
// the dropped disc entity above the jukebox, and updates redstone and comparators.
func (s *Server) EjectJukeboxDisc(dimension string, x, y, z int) (world.ItemStack, bool, world.BlockUpdateResult) {
	var res world.BlockUpdateResult
	if s == nil {
		return world.ItemStack{}, false, res
	}
	dim := world.NormalizeDimension(dimension)
	key := blockPosDimKey{dim: dim, x: x, y: y, z: z}

	st := s.jukeboxStore()
	st.mu.Lock()
	jb, exists := st.jukeboxes[key]
	if !exists || jb == nil || !jb.HasRecord() {
		st.mu.Unlock()
		return world.ItemStack{}, false, res
	}
	disc := jb.RecordItem
	delete(st.jukeboxes, key)
	st.mu.Unlock()

	cache := s.BindNoteBlockAndJukeboxRedstone(dim)
	if cache != nil {
		curState := cache.GetBlock(x, y, z)
		if IsJukeboxBlock(curState) {
			falseState := JukeboxBlockState(false)
			_, res = cache.ApplyBlockWithUpdates(x, y, z, falseState)
			nbRes := cache.UpdateNeighbors(x, y, z)
			res.Changes = append(res.Changes, nbRes.Changes...)
			s.broadcastBlockUpdateInDim(dim, x, y, z, falseState)
		}
		compRes := cache.UpdateComparatorsAround(x, y, z)
		res.Changes = append(res.Changes, compRes.Changes...)
		for _, ch := range res.Changes {
			s.broadcastBlockUpdateInDim(dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
		}
	}

	// Broadcast LevelEvent 1011 (STOP_JUKEBOX_SONG).
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, PlayLevelEventCB,
		EncodeLevelEventPacket(LevelEventStopJukeboxSong, x, y, z, 0, false))

	s.BroadcastJukeboxBlockEntityData(dim, x, y, z)
	s.EmitGameEvent(dim, GameEventJukeboxStopPlay, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{})
	s.NotifyJukeboxPlayingForAllays(dim, x, y, z, false)
	s.notifyJukeboxParrots(dim, x, y, z)

	// Spawn the ejected disc item entity above the jukebox (matching JukeboxBlockEntity.popOutTheItem).
	_, _ = s.SpawnItemEntityInDimension(dim, float64(x)+0.5, float64(y)+1.01, float64(z)+0.5, disc)

	_ = s.SaveJukeboxes()
	return disc, true, res
}

// InteractJukebox handles a player right-clicking a minecraft:jukebox at (x, y, z):
//   - If the jukebox holds a disc, ejects it and stops playback.
//   - If the jukebox is empty and the player holds a music disc, inserts 1 disc,
//     starts playback, and checks the "Sound of Music" (play_jukebox_in_meadows)
//     advancement when the jukebox is in a minecraft:meadow biome.
func (s *Server) InteractJukebox(session *PlayerSession, hand int32, x, y, z int) (bool, world.BlockUpdateResult) {
	var res world.BlockUpdateResult
	if s == nil || session == nil || session.IsDead() {
		return false, res
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false, res
	}
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.BindNoteBlockAndJukeboxRedstone(dim)
	if cache != nil {
		state := cache.GetBlock(x, y, z)
		if state != world.StateAir && !IsJukeboxBlock(state) {
			return false, res
		}
		// If the block state has has_record=true or the store holds a record, eject first.
		if state == JukeboxBlockState(true) {
			if _, ejected, ejRes := s.EjectJukeboxDisc(dim, x, y, z); ejected {
				return true, ejRes
			}
			// State was out of sync with store; reset to has_record=false.
			falseState := JukeboxBlockState(false)
			_, res = cache.ApplyBlockWithUpdates(x, y, z, falseState)
			s.broadcastBlockUpdateInDim(dim, x, y, z, falseState)
			return true, res
		}
	}
	if _, ejected, ejRes := s.EjectJukeboxDisc(dim, x, y, z); ejected {
		return true, ejRes
	}

	slot, held := session.handSlotAndStack(hand)
	if !IsMusicDiscItem(held) {
		return false, res
	}

	inserted, insRes := s.InsertJukeboxDisc(dim, x, y, z, held)
	if !inserted {
		return false, res
	}

	// Consume 1 disc in survival/adventure mode.
	if snap.GameMode != GameModeCreative {
		rem := held.Count - 1
		if rem <= 0 {
			session.SetInventorySlot(slot, world.ItemStack{})
		} else {
			next := world.NewItemStack(held.ResolvedItemID(), rem)
			if next.IsEmpty() {
				next = world.NewNamedItemStack(held.ResolvedID(), rem)
			}
			session.SetInventorySlot(slot, next)
		}
		s.syncPlayerInventorySlot(session, slot)
	}

	// Check "Sound of Music" (minecraft:adventure/play_jukebox_in_meadows):
	// triggers when a jukebox is played in a minecraft:meadow biome.
	if cache != nil {
		meadowIdx := registry.Index("minecraft:worldgen/biome", "minecraft:meadow")
		if meadowIdx >= 0 && int(cache.GetBiomeAt(x, y, z)) == meadowIdx {
			s.TriggerPlayJukeboxInMeadows(session)
		}
	}

	return true, insRes
}

// BreakJukeboxAt cleans up jukebox state when a jukebox block at (dimension, x, y, z)
// is broken: stops playback (LevelEvent 1011), spawns the dropped disc if present,
// and updates redstone and comparators.
func (s *Server) BreakJukeboxAt(dimension string, x, y, z int) (world.ItemStack, world.BlockUpdateResult) {
	disc, _, res := s.EjectJukeboxDisc(dimension, x, y, z)
	return disc, res
}

// TickJukeboxes advances all actively playing jukeboxes by 1 server tick (50ms):
//   - Emits a note particle and `jukebox_play` game event above the jukebox every 20 ticks (matching JukeboxSongPlayer.tick).
//   - When ticks_since_song_started reaches song.LengthInTicks() + 20, stops active
//     playback (Playing = false), broadcasts LevelEvent 1011, and updates adjacent
//     redstone (dropping direct redstone power from 15 to 0 while keeping has_record=true
//     and comparator output active).
func (s *Server) TickJukeboxes() {
	if s == nil {
		return
	}
	st := s.jukeboxStore()

	type finishedEntry struct {
		key blockPosDimKey
	}
	type particleEntry struct {
		key  blockPosDimKey
		note int
	}

	var finished []finishedEntry
	var particles []particleEntry

	st.mu.Lock()
	for key, jb := range st.jukeboxes {
		if jb == nil || !jb.HasRecord() || !jb.Playing {
			continue
		}
		song, ok := jb.Song()
		if !ok {
			jb.Playing = false
			continue
		}
		if song.HasFinished(jb.TicksSinceSongStarted) {
			jb.Playing = false
			jb.TicksSinceSongStarted = 0
			finished = append(finished, finishedEntry{key: key})
			continue
		}
		if jb.TicksSinceSongStarted%20 == 0 {
			// Vanilla JukeboxSongPlayer.spawnMusicParticles uses a note index 0..24;
			// derive a deterministic cycling note from ticks_since_song_started.
			noteIdx := int((jb.TicksSinceSongStarted / 20) % 25)
			particles = append(particles, particleEntry{
				key:  key,
				note: noteIdx,
			})
		}
		jb.TicksSinceSongStarted++
	}
	st.mu.Unlock()

	for _, p := range particles {
		cx := int32(p.key.x >> 4)
		cz := int32(p.key.z >> 4)
		s.BroadcastDimensionChunk(p.key.dim, cx, cz, PlayLevelParticlesCB,
			EncodeNoteParticlePacket(float64(p.key.x)+0.5, float64(p.key.y)+1.2, float64(p.key.z)+0.5, p.note))
		s.EmitGameEvent(p.key.dim, GameEventJukeboxPlay, float64(p.key.x)+0.5, float64(p.key.y)+0.5, float64(p.key.z)+0.5, VibrationSource{})
	}

	if len(finished) > 0 {
		for _, f := range finished {
			cx := int32(f.key.x >> 4)
			cz := int32(f.key.z >> 4)
			s.BroadcastDimensionChunk(f.key.dim, cx, cz, PlayLevelEventCB,
				EncodeLevelEventPacket(LevelEventStopJukeboxSong, f.key.x, f.key.y, f.key.z, 0, false))

			s.EmitGameEvent(f.key.dim, GameEventJukeboxStopPlay, float64(f.key.x)+0.5, float64(f.key.y)+0.5, float64(f.key.z)+0.5, VibrationSource{})
			s.NotifyJukeboxPlayingForAllays(f.key.dim, f.key.x, f.key.y, f.key.z, false)
			s.notifyJukeboxParrots(f.key.dim, f.key.x, f.key.y, f.key.z)
			s.syncShowcaseChunkInMemory(f.key.dim, f.key.x, f.key.z)

			if cache := s.BindNoteBlockAndJukeboxRedstone(f.key.dim); cache != nil {
				// Re-trigger redstone propagation around the jukebox now that its
				// direct redstone signal dropped from 15 to 0, while keeping
				// has_record=true on the block state.
				nbRes := cache.UpdateNeighbors(f.key.x, f.key.y, f.key.z)
				compRes := cache.UpdateComparatorsAround(f.key.x, f.key.y, f.key.z)
				for _, ch := range nbRes.Changes {
					s.broadcastBlockUpdateInDim(f.key.dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
				}
				for _, ch := range compRes.Changes {
					s.broadcastBlockUpdateInDim(f.key.dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
				}
			}
		}
		_ = s.SaveJukeboxes()
	}
}

// HopperTryInsertIntoJukebox attempts to insert 1 music disc from stack into an
// empty jukebox at (dimension, x, y, z), returning whether insertion succeeded
// and the remaining stack.
func (s *Server) HopperTryInsertIntoJukebox(dimension string, x, y, z int, stack world.ItemStack) (bool, world.ItemStack, world.BlockUpdateResult) {
	var res world.BlockUpdateResult
	if s == nil || !IsMusicDiscItem(stack) {
		return false, stack, res
	}
	inserted, insRes := s.InsertJukeboxDisc(dimension, x, y, z, stack)
	if !inserted {
		return false, stack, res
	}
	rem := stack.Count - 1
	var out world.ItemStack
	if rem > 0 {
		out = world.NewItemStack(stack.ResolvedItemID(), rem)
		if out.IsEmpty() {
			out = world.NewNamedItemStack(stack.ResolvedID(), rem)
		}
	}
	return true, out, insRes
}

// HopperTryExtractFromJukebox attempts to extract a music disc from the jukebox
// at (dimension, x, y, z) into a hopper, stopping any active playback, setting
// has_record=false, and updating redstone and comparators without spawning a
// world item entity.
func (s *Server) HopperTryExtractFromJukebox(dimension string, x, y, z int) (world.ItemStack, bool, world.BlockUpdateResult) {
	var res world.BlockUpdateResult
	if s == nil {
		return world.ItemStack{}, false, res
	}
	dim := world.NormalizeDimension(dimension)
	key := blockPosDimKey{dim: dim, x: x, y: y, z: z}

	st := s.jukeboxStore()
	st.mu.Lock()
	jb, exists := st.jukeboxes[key]
	if !exists || jb == nil || !jb.HasRecord() {
		st.mu.Unlock()
		return world.ItemStack{}, false, res
	}
	disc := jb.RecordItem
	delete(st.jukeboxes, key)
	st.mu.Unlock()

	cache := s.BindNoteBlockAndJukeboxRedstone(dim)
	if cache != nil {
		curState := cache.GetBlock(x, y, z)
		if IsJukeboxBlock(curState) {
			falseState := JukeboxBlockState(false)
			_, res = cache.ApplyBlockWithUpdates(x, y, z, falseState)
			nbRes := cache.UpdateNeighbors(x, y, z)
			res.Changes = append(res.Changes, nbRes.Changes...)
			s.broadcastBlockUpdateInDim(dim, x, y, z, falseState)
		}
		compRes := cache.UpdateComparatorsAround(x, y, z)
		res.Changes = append(res.Changes, compRes.Changes...)
		for _, ch := range res.Changes {
			s.broadcastBlockUpdateInDim(dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
		}
	}

	cx := int32(x >> 4)
	cz := int32(z >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, PlayLevelEventCB,
		EncodeLevelEventPacket(LevelEventStopJukeboxSong, x, y, z, 0, false))

	s.BroadcastJukeboxBlockEntityData(dim, x, y, z)
	s.EmitGameEvent(dim, GameEventJukeboxStopPlay, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{})
	s.NotifyJukeboxPlayingForAllays(dim, x, y, z, false)
	s.notifyJukeboxParrots(dim, x, y, z)

	_ = s.SaveJukeboxes()
	return disc, true, res
}

// BroadcastJukeboxBlockEntityData broadcasts ClientboundBlockEntityDataPacket
// (`0x06`, `BlockEntityTypeJukebox = 4`) for the jukebox at (dimension, x, y, z).
func (s *Server) BroadcastJukeboxBlockEntityData(dimension string, x, y, z int) {
	if s == nil {
		return
	}
	dim := world.NormalizeDimension(dimension)
	s.syncShowcaseChunkInMemory(dim, x, z)
	jb, _ := s.GetJukeboxAt(dim, x, y, z)
	pkt := EncodeBlockEntityDataPacket(x, y, z, BlockEntityTypeJukebox, jb.ToUpdateTagNBT())
	s.BroadcastDimensionChunk(dim, int32(x>>4), int32(z>>4), PlayBlockEntityDataCB, pkt)
}

// HydrateChunkJukeboxes inspects all `world.StructureBlockEntity` entries on the
// loaded chunk (dim, cx, cz) and registers any `minecraft:jukebox` block entities.
func (s *Server) HydrateChunkJukeboxes(dim string, cx, cz int32) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	sbes := cache.LoadedChunkStructureBlockEntities(cx, cz)
	if len(sbes) == 0 {
		return 0
	}
	st := s.jukeboxStore()
	st.mu.Lock()
	var hydrated []*JukeboxBlockEntity
	for _, sbe := range sbes {
		if canonicalResourceName(sbe.ID) != "minecraft:jukebox" {
			continue
		}
		key := blockPosDimKey{dim: normDim, x: sbe.X, y: sbe.Y, z: sbe.Z}
		if _, exists := st.jukeboxes[key]; exists {
			continue
		}
		var disc world.ItemStack
		for _, item := range sbe.Items {
			if item.ItemID != "" && item.Count > 0 {
				disc = world.NewNamedItemStack(item.ItemID, int32(item.Count))
				break
			}
		}
		if disc.IsEmpty() || !IsMusicDiscItem(disc) {
			continue
		}
		jb := &JukeboxBlockEntity{
			Dimension:  normDim,
			X:          sbe.X,
			Y:          sbe.Y,
			Z:          sbe.Z,
			RecordItem: disc,
			Playing:    false,
		}
		st.jukeboxes[key] = jb
		hydrated = append(hydrated, jb.Clone())
	}
	st.mu.Unlock()

	for _, jb := range hydrated {
		s.syncLoadedJukeboxBlockState(jb)
	}
	return len(hydrated)
}
