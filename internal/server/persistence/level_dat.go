package persistence

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// Vanilla 26.1.2 level.dat and Anvil DataVersion constants.
const (
	LevelDatDataVersion    int32  = 4790
	LevelDatNBTVersion     int32  = 19133
	LevelDatVersionName    string = "26.1.2"
	LevelDatVersionID      int32  = 4790
	LevelDatSeries         string = "main"
	LegacyLevelFlatCutoff  int32  = 2844 // 21w43a (1.18): chunk NBT moved from root."Level" to flat root
	RegionIOGenVersion2612 int32  = world.GeneratorVersion

	// Default vanilla timing constants used in DefaultLevelData.
	defaultWeatherClearMinTicks        int32 = 12000
	defaultWeatherThunderDelayMinTicks int32 = 12000
	defaultGameModeSurvival            int32 = 0
	defaultDifficultyNormal            byte  = 2
)

// LevelData represents the complete vanilla Minecraft 26.1.2 level.dat "Data" compound.
type LevelData struct {
	DataVersion     int32
	Version         int32
	VersionName     string
	VersionID       int32
	VersionSnapshot bool
	VersionSeries   string

	LevelName        string
	Seed             int64
	GenerateFeatures bool
	BonusChest       bool
	GeneratorName    string

	SpawnX     int32
	SpawnY     int32
	SpawnZ     int32
	SpawnAngle float32

	Time       int64
	DayTime    int64
	LastPlayed int64

	GameType         int32
	Hardcore         bool
	Difficulty       byte
	DifficultyLocked bool
	AllowCommands    bool
	Initialized      bool
	WasModded        bool

	Raining          bool
	RainTime         int32
	Thundering       bool
	ThunderTime      int32
	ClearWeatherTime int32

	WanderingTraderSpawnDelay  int32
	WanderingTraderSpawnChance int32

	WorldBorder       WorldBorderSettings
	GameRules         map[string]string
	ServerBrands      []string
	EnabledFeatures   []string
	DataPacksEnabled  []string
	DataPacksDisabled []string

	DragonFight      *nbt.Compound
	CustomBossEvents *nbt.Compound
	ScheduledEvents  []nbt.Tag
}

// DefaultLevelData returns a LevelData initialized with vanilla 26.1.2 defaults.
// When defaultGameRules is non-nil, a fresh copy is populated in GameRules.
func DefaultLevelData(defaultGameRules map[string]string) LevelData {
	rules := make(map[string]string, len(defaultGameRules))
	for k, v := range defaultGameRules {
		rules[k] = v
	}
	return LevelData{
		DataVersion:                LevelDatDataVersion,
		Version:                    LevelDatNBTVersion,
		VersionName:                LevelDatVersionName,
		VersionID:                  LevelDatVersionID,
		VersionSnapshot:            false,
		VersionSeries:              LevelDatSeries,
		LevelName:                  "world",
		Seed:                       0,
		GenerateFeatures:           true,
		BonusChest:                 false,
		GeneratorName:              "minecraft:normal",
		SpawnX:                     8,
		SpawnY:                     int32(world.FlatSurfaceY + 1),
		SpawnZ:                     8,
		SpawnAngle:                 0,
		Time:                       0,
		DayTime:                    0,
		LastPlayed:                 time.Now().UnixMilli(),
		GameType:                   defaultGameModeSurvival,
		Hardcore:                   false,
		Difficulty:                 defaultDifficultyNormal,
		DifficultyLocked:           false,
		AllowCommands:              true,
		Initialized:                true,
		WasModded:                  false,
		Raining:                    false,
		RainTime:                   defaultWeatherClearMinTicks,
		Thundering:                 false,
		ThunderTime:                defaultWeatherThunderDelayMinTicks,
		ClearWeatherTime:           0,
		WanderingTraderSpawnDelay:  24000,
		WanderingTraderSpawnChance: 25,
		WorldBorder:                DefaultWorldBorderSettings(),
		GameRules:                  rules,
		ServerBrands:               []string{"RegionIO"},
		EnabledFeatures:            []string{"minecraft:vanilla"},
		DataPacksEnabled:           []string{"vanilla"},
		DataPacksDisabled:          nil,
	}
}

// LevelDataToNBT serializes LevelData into a vanilla 26.1.2 root compound wrapping "Data".
func LevelDataToNBT(ld LevelData) *nbt.Compound {
	if ld.DataVersion <= 0 {
		ld.DataVersion = LevelDatDataVersion
	}
	if ld.Version <= 0 {
		ld.Version = LevelDatNBTVersion
	}
	if ld.VersionName == "" {
		ld.VersionName = LevelDatVersionName
	}
	if ld.VersionID <= 0 {
		ld.VersionID = ld.DataVersion
	}
	if ld.VersionSeries == "" {
		ld.VersionSeries = LevelDatSeries
	}
	if ld.LevelName == "" {
		ld.LevelName = "world"
	}
	if ld.GeneratorName == "" {
		ld.GeneratorName = "minecraft:normal"
	}
	if ld.WorldBorder.Size <= 0 {
		ld.WorldBorder = DefaultWorldBorderSettings()
	}

	data := nbt.NewCompound()
	data.Set("DataVersion", nbt.Int(ld.DataVersion))
	data.Set("version", nbt.Int(ld.Version))
	data.Set("LevelName", nbt.String(ld.LevelName))
	data.Set("initialized", BoolByte(ld.Initialized))
	data.Set("WasModded", BoolByte(ld.WasModded))
	data.Set("allowCommands", BoolByte(ld.AllowCommands))
	data.Set("hardcore", BoolByte(ld.Hardcore))
	data.Set("GameType", nbt.Int(ld.GameType))
	data.Set("Difficulty", nbt.Byte(int8(ld.Difficulty)))
	data.Set("DifficultyLocked", BoolByte(ld.DifficultyLocked))

	data.Set("Time", nbt.Long(ld.Time))
	data.Set("DayTime", nbt.Long(ld.DayTime))
	data.Set("LastPlayed", nbt.Long(ld.LastPlayed))

	data.Set("SpawnX", nbt.Int(ld.SpawnX))
	data.Set("SpawnY", nbt.Int(ld.SpawnY))
	data.Set("SpawnZ", nbt.Int(ld.SpawnZ))
	data.Set("SpawnAngle", nbt.Float(ld.SpawnAngle))

	data.Set("raining", BoolByte(ld.Raining))
	data.Set("rainTime", nbt.Int(ld.RainTime))
	data.Set("thundering", BoolByte(ld.Thundering))
	data.Set("thunderTime", nbt.Int(ld.ThunderTime))
	data.Set("clearWeatherTime", nbt.Int(ld.ClearWeatherTime))

	data.Set("WanderingTraderSpawnDelay", nbt.Int(ld.WanderingTraderSpawnDelay))
	data.Set("WanderingTraderSpawnChance", nbt.Int(ld.WanderingTraderSpawnChance))

	// Version compound
	verComp := nbt.NewCompound().
		Set("Id", nbt.Int(ld.VersionID)).
		Set("Name", nbt.String(ld.VersionName)).
		Set("Series", nbt.String(ld.VersionSeries)).
		Set("Snapshot", BoolByte(ld.VersionSnapshot))
	data.Set("Version", verComp)

	// WorldGenSettings compound
	dimsComp := nbt.NewCompound()
	for _, dim := range []struct {
		key      string
		settings string
		biomeSrc *nbt.Compound
	}{
		{
			key:      world.DimensionOverworld,
			settings: "minecraft:overworld",
			biomeSrc: nbt.NewCompound().
				Set("type", nbt.String("minecraft:multi_noise")).
				Set("preset", nbt.String("minecraft:overworld")),
		},
		{
			key:      world.DimensionNether,
			settings: "minecraft:nether",
			biomeSrc: nbt.NewCompound().
				Set("type", nbt.String("minecraft:multi_noise")).
				Set("preset", nbt.String("minecraft:nether")),
		},
		{
			key:      world.DimensionEnd,
			settings: "minecraft:end",
			biomeSrc: nbt.NewCompound().
				Set("type", nbt.String("minecraft:the_end")),
		},
	} {
		genComp := nbt.NewCompound().
			Set("type", nbt.String("minecraft:noise")).
			Set("settings", nbt.String(dim.settings)).
			Set("biome_source", dim.biomeSrc)
		dimsComp.Set(dim.key, nbt.NewCompound().
			Set("type", nbt.String(dim.key)).
			Set("generator", genComp))
	}
	wgs := nbt.NewCompound().
		Set("seed", nbt.Long(ld.Seed)).
		Set("generate_features", BoolByte(ld.GenerateFeatures)).
		Set("bonus_chest", BoolByte(ld.BonusChest)).
		Set("dimensions", dimsComp)
	data.Set("WorldGenSettings", wgs)
	// Also store RandomSeed for legacy tools reading level.dat directly.
	data.Set("RandomSeed", nbt.Long(ld.Seed))
	data.Set("generatorName", nbt.String(ld.GeneratorName))

	// World border (both 26.1.2 world_border subcompound and legacy Border* keys)
	data.Set("world_border", ld.WorldBorder.ToNBT())
	data.Set("BorderCenterX", nbt.Double(ld.WorldBorder.CenterX))
	data.Set("BorderCenterZ", nbt.Double(ld.WorldBorder.CenterZ))
	data.Set("BorderSize", nbt.Double(ld.WorldBorder.Size))
	data.Set("BorderSafeZone", nbt.Double(ld.WorldBorder.SafeZone))
	data.Set("BorderDamagePerBlock", nbt.Double(ld.WorldBorder.DamagePerBlock))
	data.Set("BorderWarningBlocks", nbt.Double(float64(ld.WorldBorder.WarningBlocks)))
	data.Set("BorderWarningTime", nbt.Double(float64(ld.WorldBorder.WarningTime)))
	data.Set("BorderSizeLerpTime", nbt.Long(ld.WorldBorder.LerpTime))
	data.Set("BorderSizeLerpTarget", nbt.Double(ld.WorldBorder.LerpTarget))

	// GameRules compound
	rulesComp := nbt.NewCompound()
	ruleKeys := make([]string, 0, len(ld.GameRules))
	for k := range ld.GameRules {
		ruleKeys = append(ruleKeys, k)
	}
	sort.Strings(ruleKeys)
	for _, k := range ruleKeys {
		rulesComp.Set(k, nbt.String(ld.GameRules[k]))
	}
	data.Set("GameRules", rulesComp)

	// ServerBrands, enabled_features, DataPacks
	brands := ld.ServerBrands
	if len(brands) == 0 {
		brands = []string{"RegionIO"}
	}
	data.Set("ServerBrands", StringsToNBTList(brands))

	features := ld.EnabledFeatures
	if len(features) == 0 {
		features = []string{"minecraft:vanilla"}
	}
	data.Set("enabled_features", StringsToNBTList(features))

	dpEnabled := ld.DataPacksEnabled
	if len(dpEnabled) == 0 {
		dpEnabled = []string{"vanilla"}
	}
	dpComp := nbt.NewCompound().
		Set("Enabled", StringsToNBTList(dpEnabled)).
		Set("Disabled", StringsToNBTList(ld.DataPacksDisabled))
	data.Set("DataPacks", dpComp)

	if ld.DragonFight != nil {
		data.Set("DragonFight", ld.DragonFight)
	} else {
		data.Set("DragonFight", nbt.NewCompound())
	}
	if ld.CustomBossEvents != nil {
		data.Set("CustomBossEvents", ld.CustomBossEvents)
	} else {
		data.Set("CustomBossEvents", nbt.NewCompound())
	}
	data.Set("ScheduledEvents", nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  ld.ScheduledEvents,
	})

	return nbt.NewCompound().Set("Data", data)
}

// LevelDataFromNBT parses a LevelData from a level.dat root compound (either
// wrapping a "Data" subcompound or flat at the root).
func LevelDataFromNBT(root *nbt.Compound, defaultGameRules map[string]string) (LevelData, error) {
	ld := DefaultLevelData(defaultGameRules)
	if root == nil {
		return ld, errors.New("server: nil level.dat NBT compound")
	}
	data := root
	if dTag, ok := root.Get("Data"); ok {
		if sub, ok := dTag.(*nbt.Compound); ok && sub != nil {
			data = sub
		}
	}

	if v, ok := Int32(data, "DataVersion"); ok {
		ld.DataVersion = v
	}
	if v, ok := Int32(data, "version"); ok {
		ld.Version = v
	}
	if s, ok := StringTag(data, "LevelName"); ok {
		ld.LevelName = s
	}
	if b, ok := BoolVal(data, "initialized"); ok {
		ld.Initialized = b
	}
	if b, ok := BoolVal(data, "WasModded"); ok {
		ld.WasModded = b
	}
	if b, ok := BoolVal(data, "allowCommands"); ok {
		ld.AllowCommands = b
	}
	if b, ok := BoolVal(data, "hardcore"); ok {
		ld.Hardcore = b
	}
	if v, ok := Int32(data, "GameType"); ok {
		ld.GameType = v
	}
	if v, ok := Int32(data, "Difficulty"); ok && v >= 0 && v <= 3 {
		ld.Difficulty = byte(v)
	}
	if b, ok := BoolVal(data, "DifficultyLocked"); ok {
		ld.DifficultyLocked = b
	}

	if v, ok := Int64(data, "Time"); ok {
		ld.Time = v
	}
	if v, ok := Int64(data, "DayTime"); ok {
		ld.DayTime = v
	}
	if v, ok := Int64(data, "LastPlayed"); ok {
		ld.LastPlayed = v
	}

	if v, ok := Int32(data, "SpawnX"); ok {
		ld.SpawnX = v
	}
	if v, ok := Int32(data, "SpawnY"); ok {
		ld.SpawnY = v
	}
	if v, ok := Int32(data, "SpawnZ"); ok {
		ld.SpawnZ = v
	}
	if v, ok := Float64(data, "SpawnAngle"); ok {
		ld.SpawnAngle = float32(v)
	}

	if b, ok := BoolVal(data, "raining"); ok {
		ld.Raining = b
	}
	if v, ok := Int32(data, "rainTime"); ok {
		ld.RainTime = v
	}
	if b, ok := BoolVal(data, "thundering"); ok {
		ld.Thundering = b
	}
	if v, ok := Int32(data, "thunderTime"); ok {
		ld.ThunderTime = v
	}
	if v, ok := Int32(data, "clearWeatherTime"); ok {
		ld.ClearWeatherTime = v
	}

	if v, ok := Int32(data, "WanderingTraderSpawnDelay"); ok {
		ld.WanderingTraderSpawnDelay = v
	}
	if v, ok := Int32(data, "WanderingTraderSpawnChance"); ok {
		ld.WanderingTraderSpawnChance = v
	}

	if vTag, ok := data.Get("Version"); ok {
		if vc, ok := vTag.(*nbt.Compound); ok && vc != nil {
			if id, ok := Int32(vc, "Id"); ok {
				ld.VersionID = id
			}
			if name, ok := StringTag(vc, "Name"); ok {
				ld.VersionName = name
			}
			if series, ok := StringTag(vc, "Series"); ok {
				ld.VersionSeries = series
			}
			if snap, ok := BoolVal(vc, "Snapshot"); ok {
				ld.VersionSnapshot = snap
			}
		}
	}

	if seed, ok := Int64(data, "RandomSeed"); ok {
		ld.Seed = seed
	}
	if genName, ok := StringTag(data, "generatorName"); ok {
		ld.GeneratorName = genName
	}
	if wgsTag, ok := data.Get("WorldGenSettings"); ok {
		if wgs, ok := wgsTag.(*nbt.Compound); ok && wgs != nil {
			if seed, ok := Int64(wgs, "seed"); ok {
				ld.Seed = seed
			}
			if gf, ok := BoolVal(wgs, "generate_features"); ok {
				ld.GenerateFeatures = gf
			}
			if bc, ok := BoolVal(wgs, "bonus_chest"); ok {
				ld.BonusChest = bc
			}
		}
	}

	ld.WorldBorder = WorldBorderSettingsFromNBT(data)

	if grTag, ok := data.Get("GameRules"); ok {
		if grComp, ok := grTag.(*nbt.Compound); ok && grComp != nil {
			for _, k := range grComp.Keys() {
				if vTag, ok := grComp.Get(k); ok {
					switch tv := vTag.(type) {
					case nbt.String:
						ld.GameRules[k] = string(tv)
					case nbt.Byte:
						ld.GameRules[k] = strconv.FormatBool(tv != 0)
					case nbt.Int:
						ld.GameRules[k] = strconv.Itoa(int(tv))
					}
				}
			}
		}
	}

	if sb, ok := StringSlice(data, "ServerBrands"); ok && len(sb) > 0 {
		ld.ServerBrands = sb
	}
	if ef, ok := StringSlice(data, "enabled_features"); ok && len(ef) > 0 {
		ld.EnabledFeatures = ef
	}
	if dpTag, ok := data.Get("DataPacks"); ok {
		if dpc, ok := dpTag.(*nbt.Compound); ok && dpc != nil {
			if en, ok := StringSlice(dpc, "Enabled"); ok {
				ld.DataPacksEnabled = en
			}
			if dis, ok := StringSlice(dpc, "Disabled"); ok {
				ld.DataPacksDisabled = dis
			}
		}
	}
	if dfTag, ok := data.Get("DragonFight"); ok {
		if dfc, ok := dfTag.(*nbt.Compound); ok {
			ld.DragonFight = dfc
		}
	}
	if cbTag, ok := data.Get("CustomBossEvents"); ok {
		if cbc, ok := cbTag.(*nbt.Compound); ok {
			ld.CustomBossEvents = cbc
		}
	}
	if seTag, ok := data.Get("ScheduledEvents"); ok {
		if sel, ok := seTag.(nbt.List); ok {
			ld.ScheduledEvents = sel.Elems
		}
	}

	return ld, nil
}

// MarshalLevelDat encodes LevelData as gzip-compressed named NBT (matching vanilla level.dat).
func MarshalLevelDat(ld LevelData) ([]byte, error) {
	return MarshalGzipNBT(LevelDataToNBT(ld))
}

// UnmarshalLevelDat decodes LevelData from gzip-compressed or raw uncompressed NBT bytes.
func UnmarshalLevelDat(raw []byte, defaultGameRules map[string]string) (LevelData, error) {
	if len(raw) == 0 {
		return DefaultLevelData(defaultGameRules), errors.New("server: empty level.dat payload")
	}
	payload := raw
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return DefaultLevelData(defaultGameRules), fmt.Errorf("server: gunzip level.dat: %w", err)
		}
		decompressed, err := io.ReadAll(zr)
		_ = zr.Close()
		if err != nil {
			return DefaultLevelData(defaultGameRules), fmt.Errorf("server: read gunzipped level.dat: %w", err)
		}
		payload = decompressed
	}
	_, tag, err := nbt.UnmarshalNamed(payload)
	if err != nil {
		tag, err = nbt.Unmarshal(payload)
		if err != nil {
			return DefaultLevelData(defaultGameRules), fmt.Errorf("server: decode level.dat NBT: %w", err)
		}
	}
	comp, ok := tag.(*nbt.Compound)
	if !ok || comp == nil {
		return DefaultLevelData(defaultGameRules), errors.New("server: level.dat root tag is not a compound")
	}
	return LevelDataFromNBT(comp, defaultGameRules)
}

// LevelDatPath returns `<worldDir>/level.dat`, or "" when worldDir is empty.
func LevelDatPath(worldDir string) string {
	if worldDir == "" {
		return ""
	}
	return filepath.Join(worldDir, "level.dat")
}

// SaveLevelDatFile writes ld atomically to `<worldDir>/level.dat`, rotating any
// existing file to `<worldDir>/level.dat_old`.
func SaveLevelDatFile(worldDir string, ld LevelData) error {
	path := LevelDatPath(worldDir)
	if path == "" {
		return nil
	}
	encoded, err := MarshalLevelDat(ld)
	if err != nil {
		return err
	}
	return WriteFileAtomicWithBackup(path, path+"_old", encoded, 0o644)
}

// LoadLevelDatFile reads `<worldDir>/level.dat`, falling back to `level.dat_old`
// when primary is missing or corrupted. Returns (ld, loaded, err).
func LoadLevelDatFile(worldDir string, defaultGameRules map[string]string) (LevelData, bool, error) {
	path := LevelDatPath(worldDir)
	if path == "" {
		return DefaultLevelData(defaultGameRules), false, nil
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		ld, parseErr := UnmarshalLevelDat(raw, defaultGameRules)
		if parseErr == nil {
			return ld, true, nil
		}
		// Fall back to level.dat_old on corrupted primary level.dat.
		if oldRaw, oldErr := os.ReadFile(path + "_old"); oldErr == nil {
			if oldLD, oldParseErr := UnmarshalLevelDat(oldRaw, defaultGameRules); oldParseErr == nil {
				return oldLD, true, nil
			}
		}
		return DefaultLevelData(defaultGameRules), false, parseErr
	}
	if !os.IsNotExist(err) {
		return DefaultLevelData(defaultGameRules), false, err
	}
	if oldRaw, oldErr := os.ReadFile(path + "_old"); oldErr == nil {
		oldLD, oldParseErr := UnmarshalLevelDat(oldRaw, defaultGameRules)
		if oldParseErr == nil {
			return oldLD, true, nil
		}
		return DefaultLevelData(defaultGameRules), false, oldParseErr
	}
	return DefaultLevelData(defaultGameRules), false, nil
}

// PackChunkPosLong packs chunk coordinates (cx, cz) into a single int64 using
// vanilla ChunkPos.asLong(x, z): low 32 bits = uint32(cx), high 32 bits = uint32(cz).
func PackChunkPosLong(cx, cz int32) int64 {
	return int64(uint32(cx)) | (int64(uint32(cz)) << 32)
}

// UnpackChunkPosLong unpacks a vanilla ChunkPos long back into (cx, cz).
func UnpackChunkPosLong(packed int64) (cx, cz int32) {
	return int32(uint32(packed)), int32(uint32(uint64(packed) >> 32))
}

// ForcedChunksFilePath returns the vanilla chunks.dat path for dim inside worldDir.
func ForcedChunksFilePath(worldDir, dim string) string {
	if worldDir == "" {
		return ""
	}
	switch NormalizeDimension(dim) {
	case world.DimensionNether:
		return filepath.Join(worldDir, "DIM-1", "data", "chunks.dat")
	case world.DimensionEnd:
		return filepath.Join(worldDir, "DIM1", "data", "chunks.dat")
	default:
		return filepath.Join(worldDir, "data", "chunks.dat")
	}
}

// MarshalForcedChunksNBT encodes a slice of [2]int32 chunk coordinates into
// vanilla's chunks.dat NBT format ({DataVersion: 4790, data: {Forced: [L; ...]}}).
func MarshalForcedChunksNBT(chunks [][2]int32, compress bool) ([]byte, error) {
	sorted := make([][2]int32, len(chunks))
	copy(sorted, chunks)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i][0] != sorted[j][0] {
			return sorted[i][0] < sorted[j][0]
		}
		return sorted[i][1] < sorted[j][1]
	})
	longs := make(nbt.LongArray, len(sorted))
	for i, c := range sorted {
		longs[i] = PackChunkPosLong(c[0], c[1])
	}
	inner := nbt.NewCompound().Set("Forced", longs)
	root := nbt.NewCompound().
		Set("DataVersion", nbt.Int(LevelDatDataVersion)).
		Set("data", inner)
	if !compress {
		return nbt.MarshalNamed("", root), nil
	}
	return MarshalGzipNBT(root)
}

// UnmarshalForcedChunksNBT decodes force-loaded chunk coordinates from vanilla's
// chunks.dat NBT payload (either gzipped or raw NBT).
func UnmarshalForcedChunksNBT(raw []byte) ([][2]int32, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	root, err := UnmarshalGzipNBT(raw)
	if err != nil {
		return nil, err
	}
	data := root
	if dTag, ok := root.Get("data"); ok {
		if sub, ok := dTag.(*nbt.Compound); ok && sub != nil {
			data = sub
		}
	}
	fTag, ok := data.Get("Forced")
	if !ok {
		return nil, nil
	}
	longs, ok := fTag.(nbt.LongArray)
	if !ok {
		return nil, errors.New("server: chunks.dat Forced tag is not a LongArray")
	}
	out := make([][2]int32, 0, len(longs))
	for _, packed := range longs {
		cx, cz := UnpackChunkPosLong(packed)
		out = append(out, [2]int32{cx, cz})
	}
	return out, nil
}

// SaveForcedChunksFile atomically persists force-loaded chunk coordinates for dim.
func SaveForcedChunksFile(worldDir, dim string, chunks [][2]int32) error {
	path := ForcedChunksFilePath(worldDir, dim)
	if path == "" {
		return nil
	}
	encoded, err := MarshalForcedChunksNBT(chunks, true)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, encoded, 0o644)
}

// LoadForcedChunksFile loads force-loaded chunk coordinates for dim, returning
// (nil, false, nil) if the file does not exist.
func LoadForcedChunksFile(worldDir, dim string) ([][2]int32, bool, error) {
	path := ForcedChunksFilePath(worldDir, dim)
	if path == "" {
		return nil, false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	chunks, err := UnmarshalForcedChunksNBT(raw)
	if err != nil {
		return nil, false, err
	}
	return chunks, true, nil
}

// CurrentWorldGeneratorVersion returns the current RegionIO world generator version.
func CurrentWorldGeneratorVersion() int32 {
	return RegionIOGenVersion2612
}

// MigrateVanillaChunkNBT upgrades legacy vanilla chunk NBT layouts (including
// DataVersion < 2844 chunks nested under a "Level" compound and legacy "Sections" /
// "TileEntities" / "Ticks" tags) into the flat 26.1.2 (DataVersion 4790) layout
// expected by world.Store. Returns the migrated compound and its original DataVersion.
func MigrateVanillaChunkNBT(root *nbt.Compound) (migrated *nbt.Compound, originalDataVersion int32, err error) {
	if root == nil {
		return nil, 0, errors.New("server: nil chunk NBT compound")
	}
	origDV, _ := Int32(root, "DataVersion")
	out := nbt.NewCompound()
	for _, k := range root.Keys() {
		if k == "Level" {
			continue
		}
		if v, ok := root.Get(k); ok {
			out.Set(k, v)
		}
	}

	// Flatten pre-1.18 "Level" compound if present.
	if lvlTag, ok := root.Get("Level"); ok {
		if lvl, ok := lvlTag.(*nbt.Compound); ok && lvl != nil {
			for _, k := range lvl.Keys() {
				v, _ := lvl.Get(k)
				switch k {
				case "Sections":
					if secList, ok := v.(nbt.List); ok {
						out.Set("sections", migrateLegacySectionsNBT(secList))
					}
				case "TileEntities":
					if _, exists := out.Get("block_entities"); !exists {
						out.Set("block_entities", v)
					}
				case "TileTicks":
					if _, exists := out.Get("block_ticks"); !exists {
						out.Set("block_ticks", v)
					}
				case "LiquidTicks":
					if _, exists := out.Get("fluid_ticks"); !exists {
						out.Set("fluid_ticks", v)
					}
				case "Structures":
					if _, exists := out.Get("structures"); !exists {
						out.Set("structures", v)
					}
				default:
					if _, exists := out.Get(k); !exists {
						out.Set(k, v)
					}
				}
			}
		}
	}

	// Also convert top-level "Sections" if present.
	if _, hasSections := out.Get("sections"); !hasSections {
		if secTag, ok := out.Get("Sections"); ok {
			if secList, ok := secTag.(nbt.List); ok {
				out.Set("sections", migrateLegacySectionsNBT(secList))
			}
		}
	}

	if _, hasYPos := out.Get("yPos"); !hasYPos {
		out.Set("yPos", nbt.Int(-4))
	}
	if statusStr, ok := StringTag(out, "Status"); !ok || statusStr == "" {
		out.Set("Status", nbt.String("minecraft:full"))
	} else if !strings.Contains(statusStr, ":") {
		out.Set("Status", nbt.String("minecraft:"+statusStr))
	}
	if _, ok := out.Get("block_entities"); !ok {
		out.Set("block_entities", nbt.List{ElemID: nbt.TagCompound})
	}
	if _, ok := out.Get("structures"); !ok {
		out.Set("structures", nbt.NewCompound())
	}
	out.Set("DataVersion", nbt.Int(LevelDatDataVersion))
	out.Set("RegionIOGeneratorVersion", nbt.Int(CurrentWorldGeneratorVersion()))
	return out, origDV, nil
}

func migrateLegacySectionsNBT(legacyList nbt.List) nbt.List {
	migrated := nbt.List{ElemID: nbt.TagCompound}
	for _, elem := range legacyList.Elems {
		sc, ok := elem.(*nbt.Compound)
		if !ok || sc == nil {
			continue
		}
		newSec := nbt.NewCompound()
		for _, k := range sc.Keys() {
			if k == "Palette" || k == "BlockStates" {
				continue
			}
			if v, ok := sc.Get(k); ok {
				newSec.Set(k, v)
			}
		}
		if _, hasBS := newSec.Get("block_states"); !hasBS {
			bs := nbt.NewCompound()
			if pal, ok := sc.Get("Palette"); ok {
				bs.Set("palette", pal)
			} else {
				bs.Set("palette", nbt.List{
					ElemID: nbt.TagCompound,
					Elems:  []nbt.Tag{nbt.NewCompound().Set("Name", nbt.String("minecraft:air"))},
				})
			}
			if data, ok := sc.Get("BlockStates"); ok {
				bs.Set("data", data)
			}
			newSec.Set("block_states", bs)
		}
		if _, hasBiomes := newSec.Get("biomes"); !hasBiomes {
			newSec.Set("biomes", nbt.NewCompound().Set("palette", nbt.List{
				ElemID: nbt.TagString,
				Elems:  []nbt.Tag{nbt.String("minecraft:plains")},
			}))
		}
		migrated.Elems = append(migrated.Elems, newSec)
	}
	return migrated
}
