package persistence

import (
	"errors"
	"math"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/registry"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// JukeboxEndPaddingTicks is the vanilla 20-tick (1 second) padding added after
// floor/ceil(length_in_seconds * 20) before JukeboxSong.hasFinished returns true.
const (
	JukeboxEndPaddingTicks int64 = 20

	// BlockEntityTypeJukebox is BuiltInRegistries.BLOCK_ENTITY_TYPE index 4 ("minecraft:jukebox").
	BlockEntityTypeJukebox int32 = 4

	// GameEventJukeboxStopPlay is the vanilla GameEvent ID emitted when a jukebox stops playing.
	GameEventJukeboxStopPlay = "minecraft:jukebox_stop_play"
)

var (
	jukeboxBlockStatesOnce     sync.Once
	jukeboxStateHasRecordTrue  uint16
	jukeboxStateHasRecordFalse uint16
)

func initJukeboxBlockStates() {
	jukeboxBlockStatesOnce.Do(func() {
		if st, ok := world.BlockStateIDByProperties("minecraft:jukebox", map[string]string{"has_record": "true"}); ok {
			jukeboxStateHasRecordTrue = st
		}
		if st, ok := world.BlockStateIDByProperties("minecraft:jukebox", map[string]string{"has_record": "false"}); ok {
			jukeboxStateHasRecordFalse = st
		}
	})
}

// JukeboxBlockState returns the vanilla 26.1.2 block state ID for
// minecraft:jukebox[has_record=true] or minecraft:jukebox[has_record=false].
func JukeboxBlockState(hasRecord bool) uint16 {
	initJukeboxBlockStates()
	if hasRecord {
		return jukeboxStateHasRecordTrue
	}
	return jukeboxStateHasRecordFalse
}

// JukeboxSongDef describes one vanilla 26.1.2 minecraft:jukebox_song entry and
// its corresponding music disc item.
type JukeboxSongDef struct {
	SongID           string  // e.g. "minecraft:cat"
	ItemID           string  // e.g. "minecraft:music_disc_cat"
	SoundEvent       string  // e.g. "minecraft:music_disc.cat"
	ComparatorOutput int     // 1..15
	LengthInSeconds  float32 // vanilla length_in_seconds
}

// LengthInTicks returns ceil(length_in_seconds * 20.0), matching vanilla
// JukeboxSong.lengthInTicks().
func (s JukeboxSongDef) LengthInTicks() int64 {
	return int64(math.Ceil(float64(s.LengthInSeconds) * 20.0))
}

// HasFinished reports whether ticksSinceSongStarted has reached or exceeded
// LengthInTicks() + 20, matching vanilla JukeboxSong.hasFinished.
func (s JukeboxSongDef) HasFinished(ticksSinceSongStarted int64) bool {
	return ticksSinceSongStarted >= s.LengthInTicks()+JukeboxEndPaddingTicks
}

// RegistryIndex returns the numeric index of SongID in the synchronized
// "minecraft:jukebox_song" registry (used as the data field of LevelEvent 1010).
func (s JukeboxSongDef) RegistryIndex() int32 {
	return int32(registry.Index("minecraft:jukebox_song", s.SongID))
}

// vanillaJukeboxSongs lists all 21 music discs and jukebox songs in Minecraft 26.1.2
// (captured verbatim from data/minecraft/jukebox_song/*.json in server-26.1.2.jar).
var vanillaJukeboxSongs = []JukeboxSongDef{
	{SongID: "minecraft:11", ItemID: "minecraft:music_disc_11", SoundEvent: "minecraft:music_disc.11", ComparatorOutput: 11, LengthInSeconds: 71.0},
	{SongID: "minecraft:13", ItemID: "minecraft:music_disc_13", SoundEvent: "minecraft:music_disc.13", ComparatorOutput: 1, LengthInSeconds: 178.0},
	{SongID: "minecraft:5", ItemID: "minecraft:music_disc_5", SoundEvent: "minecraft:music_disc.5", ComparatorOutput: 15, LengthInSeconds: 178.0},
	{SongID: "minecraft:blocks", ItemID: "minecraft:music_disc_blocks", SoundEvent: "minecraft:music_disc.blocks", ComparatorOutput: 3, LengthInSeconds: 345.0},
	{SongID: "minecraft:cat", ItemID: "minecraft:music_disc_cat", SoundEvent: "minecraft:music_disc.cat", ComparatorOutput: 2, LengthInSeconds: 185.0},
	{SongID: "minecraft:chirp", ItemID: "minecraft:music_disc_chirp", SoundEvent: "minecraft:music_disc.chirp", ComparatorOutput: 4, LengthInSeconds: 185.0},
	{SongID: "minecraft:creator", ItemID: "minecraft:music_disc_creator", SoundEvent: "minecraft:music_disc.creator", ComparatorOutput: 12, LengthInSeconds: 176.0},
	{SongID: "minecraft:creator_music_box", ItemID: "minecraft:music_disc_creator_music_box", SoundEvent: "minecraft:music_disc.creator_music_box", ComparatorOutput: 11, LengthInSeconds: 73.0},
	{SongID: "minecraft:far", ItemID: "minecraft:music_disc_far", SoundEvent: "minecraft:music_disc.far", ComparatorOutput: 5, LengthInSeconds: 174.0},
	{SongID: "minecraft:lava_chicken", ItemID: "minecraft:music_disc_lava_chicken", SoundEvent: "minecraft:music_disc.lava_chicken", ComparatorOutput: 9, LengthInSeconds: 134.0},
	{SongID: "minecraft:mall", ItemID: "minecraft:music_disc_mall", SoundEvent: "minecraft:music_disc.mall", ComparatorOutput: 6, LengthInSeconds: 197.0},
	{SongID: "minecraft:mellohi", ItemID: "minecraft:music_disc_mellohi", SoundEvent: "minecraft:music_disc.mellohi", ComparatorOutput: 7, LengthInSeconds: 96.0},
	{SongID: "minecraft:otherside", ItemID: "minecraft:music_disc_otherside", SoundEvent: "minecraft:music_disc.otherside", ComparatorOutput: 14, LengthInSeconds: 195.0},
	{SongID: "minecraft:pigstep", ItemID: "minecraft:music_disc_pigstep", SoundEvent: "minecraft:music_disc.pigstep", ComparatorOutput: 13, LengthInSeconds: 149.0},
	{SongID: "minecraft:precipice", ItemID: "minecraft:music_disc_precipice", SoundEvent: "minecraft:music_disc.precipice", ComparatorOutput: 13, LengthInSeconds: 299.0},
	{SongID: "minecraft:relic", ItemID: "minecraft:music_disc_relic", SoundEvent: "minecraft:music_disc.relic", ComparatorOutput: 14, LengthInSeconds: 218.0},
	{SongID: "minecraft:stal", ItemID: "minecraft:music_disc_stal", SoundEvent: "minecraft:music_disc.stal", ComparatorOutput: 8, LengthInSeconds: 150.0},
	{SongID: "minecraft:strad", ItemID: "minecraft:music_disc_strad", SoundEvent: "minecraft:music_disc.strad", ComparatorOutput: 9, LengthInSeconds: 188.0},
	{SongID: "minecraft:tears", ItemID: "minecraft:music_disc_tears", SoundEvent: "minecraft:music_disc.tears", ComparatorOutput: 10, LengthInSeconds: 175.0},
	{SongID: "minecraft:wait", ItemID: "minecraft:music_disc_wait", SoundEvent: "minecraft:music_disc.wait", ComparatorOutput: 12, LengthInSeconds: 238.0},
	{SongID: "minecraft:ward", ItemID: "minecraft:music_disc_ward", SoundEvent: "minecraft:music_disc.ward", ComparatorOutput: 10, LengthInSeconds: 251.0},
}

var (
	jukeboxSongsOnce   sync.Once
	jukeboxSongByItem  map[string]JukeboxSongDef
	jukeboxSongByIDMap map[string]JukeboxSongDef
)

func initJukeboxSongTables() {
	jukeboxSongsOnce.Do(func() {
		jukeboxSongByItem = make(map[string]JukeboxSongDef, len(vanillaJukeboxSongs))
		jukeboxSongByIDMap = make(map[string]JukeboxSongDef, len(vanillaJukeboxSongs))
		for _, def := range vanillaJukeboxSongs {
			jukeboxSongByItem[def.ItemID] = def
			jukeboxSongByIDMap[def.SongID] = def
		}
	})
}

// AllJukeboxSongs returns a copy of all 21 vanilla 26.1.2 jukebox song definitions.
func AllJukeboxSongs() []JukeboxSongDef {
	out := make([]JukeboxSongDef, len(vanillaJukeboxSongs))
	copy(out, vanillaJukeboxSongs)
	return out
}

// JukeboxSongForItem looks up the jukebox song played by the given music disc item ID.
func JukeboxSongForItem(itemID string) (JukeboxSongDef, bool) {
	initJukeboxSongTables()
	def, ok := jukeboxSongByItem[CanonicalResourceName(itemID)]
	return def, ok
}

// JukeboxSongByID looks up a jukebox song definition by its song registry ID.
func JukeboxSongByID(songID string) (JukeboxSongDef, bool) {
	initJukeboxSongTables()
	def, ok := jukeboxSongByIDMap[CanonicalResourceName(songID)]
	return def, ok
}

// IsMusicDiscItem reports whether stack is a valid 26.1.2 jukebox_playable music disc.
func IsMusicDiscItem(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	_, ok := JukeboxSongForItem(stack.ResolvedID())
	return ok
}

// IsJukeboxBlock reports whether state is a minecraft:jukebox block state.
func IsJukeboxBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:jukebox"
}

// JukeboxStateWithRecord returns the minecraft:jukebox block state for hasRecord.
func JukeboxStateWithRecord(state uint16, hasRecord bool) uint16 {
	if !IsJukeboxBlock(state) {
		return state
	}
	return JukeboxBlockState(hasRecord)
}

// JukeboxBlockEntity represents a runtime and persisted minecraft:jukebox block entity.
type JukeboxBlockEntity struct {
	Dimension             string
	X                     int
	Y                     int
	Z                     int
	RecordItem            world.ItemStack
	RecordComponents      *nbt.Compound
	TicksSinceSongStarted int64
	Playing               bool
}

// Clone returns a copy of jb.
func (jb *JukeboxBlockEntity) Clone() *JukeboxBlockEntity {
	if jb == nil {
		return nil
	}
	cp := *jb
	if jb.RecordComponents != nil {
		cp.RecordComponents = world.CloneNBTCompound(jb.RecordComponents)
	}
	return &cp
}

// HasRecord reports whether this jukebox currently contains a music disc.
func (jb *JukeboxBlockEntity) HasRecord() bool {
	return jb != nil && !jb.RecordItem.IsEmpty() && IsMusicDiscItem(jb.RecordItem)
}

// Song returns the JukeboxSongDef for the currently inserted disc, if any.
func (jb *JukeboxBlockEntity) Song() (JukeboxSongDef, bool) {
	if !jb.HasRecord() {
		return JukeboxSongDef{}, false
	}
	return JukeboxSongForItem(jb.RecordItem.ResolvedID())
}

// IsPlaying reports whether the jukebox has a record and its song is currently playing.
func (jb *JukeboxBlockEntity) IsPlaying() bool {
	if !jb.HasRecord() || !jb.Playing {
		return false
	}
	song, ok := jb.Song()
	if !ok {
		return false
	}
	return !song.HasFinished(jb.TicksSinceSongStarted)
}

// ComparatorSignal returns the redstone comparator output (1..15) for the inserted disc, or 0 if empty.
func (jb *JukeboxBlockEntity) ComparatorSignal() int {
	song, ok := jb.Song()
	if !ok {
		return 0
	}
	return song.ComparatorOutput
}

// RedstoneSignal returns 15 while the jukebox song is actively playing and 0 otherwise.
func (jb *JukeboxBlockEntity) RedstoneSignal() int {
	if jb.IsPlaying() {
		return 15
	}
	return 0
}

// ToUpdateTagNBT returns the vanilla 26.1.2 BlockEntity.getUpdateTag payload for JukeboxBlockEntity.
func (jb *JukeboxBlockEntity) ToUpdateTagNBT() *nbt.Compound {
	return nbt.NewCompound()
}

// ToNBT serializes the jukebox block entity into an exact vanilla 26.1.2 block_entities NBT compound.
func (jb *JukeboxBlockEntity) ToNBT() *nbt.Compound {
	comp := nbt.NewCompound()
	if jb == nil {
		return comp
	}
	comp.Set("id", nbt.String("minecraft:jukebox"))
	comp.Set("x", nbt.Int(int32(jb.X)))
	comp.Set("y", nbt.Int(int32(jb.Y)))
	comp.Set("z", nbt.Int(int32(jb.Z)))
	comp.Set("keepPacked", nbt.Byte(0))
	if jb.HasRecord() {
		rec := nbt.NewCompound()
		rec.Set("id", nbt.String(jb.RecordItem.ResolvedID()))
		cnt := jb.RecordItem.Count
		if cnt <= 0 {
			cnt = 1
		}
		rec.Set("count", nbt.Int(cnt))
		if jb.RecordComponents != nil && jb.RecordComponents.Len() > 0 {
			rec.Set("components", world.CloneNBTCompound(jb.RecordComponents))
		}
		comp.Set("RecordItem", rec)
		if jb.IsPlaying() {
			comp.Set("ticks_since_song_started", nbt.Long(jb.TicksSinceSongStarted))
		}
	}
	return comp
}

// JukeboxBlockEntityFromNBT decodes a JukeboxBlockEntity from a vanilla block_entities NBT compound.
func JukeboxBlockEntityFromNBT(comp *nbt.Compound) (*JukeboxBlockEntity, error) {
	if comp == nil {
		return nil, errors.New("server: nil jukebox NBT")
	}
	if idStr, ok := StringTag(comp, "id"); ok && idStr != "" {
		if CanonicalResourceName(idStr) != "minecraft:jukebox" {
			return nil, errors.New("server: not a jukebox block entity")
		}
	}
	x, _ := IntTag(comp, "x")
	y, _ := IntTag(comp, "y")
	z, _ := IntTag(comp, "z")
	dim, _ := StringTag(comp, "dimension")
	if dim == "" {
		dim, _ = StringTag(comp, "Dimension")
	}
	if dim == "" {
		dim = world.DimensionOverworld
	}
	jb := &JukeboxBlockEntity{
		Dimension: world.NormalizeDimension(dim),
		X:         int(x),
		Y:         int(y),
		Z:         int(z),
	}
	if recComp, ok := CompoundTag(comp, "RecordItem"); ok && recComp != nil {
		itemID, _ := StringTag(recComp, "id")
		cnt, ok := IntTag(recComp, "count")
		if !ok || cnt <= 0 {
			cnt = 1
		}
		if itemID != "" {
			// Ensure item IDs are registered before resolving named stack when default recipe data is loaded.
			if len(recipes.DefaultRecipeData()) > 0 {
				_ = recipes.DefaultRecipeBook()
			}
			jb.RecordItem = world.NewNamedItemStack(itemID, cnt)
		}
		if comps, ok := CompoundTag(recComp, "components"); ok && comps != nil && comps.Len() > 0 {
			jb.RecordComponents = world.CloneNBTCompound(comps)
		}
	}
	if rawTicks, ok := comp.Get("ticks_since_song_started"); ok && jb.HasRecord() {
		switch v := rawTicks.(type) {
		case nbt.Long:
			jb.TicksSinceSongStarted = int64(v)
			jb.Playing = true
		case nbt.Int:
			jb.TicksSinceSongStarted = int64(v)
			jb.Playing = true
		}
		if song, ok := jb.Song(); ok && song.HasFinished(jb.TicksSinceSongStarted) {
			jb.Playing = false
		}
	}
	return jb, nil
}
