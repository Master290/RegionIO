package persistence_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/server/persistence"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

func init() {
	if data, err := os.ReadFile(filepath.Join("..", "recipe_data.zip")); err == nil && len(data) > 0 {
		recipes.SetDefaultRecipeData(data)
		_ = recipes.DefaultRecipeBook()
	}
}

func TestWriteFileAtomicAndBackup(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "state.dat")
	backup := target + "_old"

	if err := persistence.WriteFileAtomic(target, []byte("v1-payload"), 0o640); err != nil {
		t.Fatalf("WriteFileAtomic v1: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile v1: %v", err)
	}
	if string(got) != "v1-payload" {
		t.Fatalf("got %q, want %q", string(got), "v1-payload")
	}

	if err := persistence.WriteFileAtomicWithBackup(target, backup, []byte("v2-payload"), 0o644); err != nil {
		t.Fatalf("WriteFileAtomicWithBackup v2: %v", err)
	}
	gotNew, err := os.ReadFile(target)
	if err != nil || string(gotNew) != "v2-payload" {
		t.Fatalf("target=%q err=%v, want v2-payload", string(gotNew), err)
	}
	gotOld, err := os.ReadFile(backup)
	if err != nil || string(gotOld) != "v1-payload" {
		t.Fatalf("backup=%q err=%v, want v1-payload", string(gotOld), err)
	}

	// Ensure no temporary files remain.
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file: %s", e.Name())
		}
	}

	// Empty path must fail cleanly.
	if err := persistence.WriteFileAtomic("", []byte("x"), 0o644); err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestWriteFileAtomicConcurrent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "concurrent.dat")

	const workers = 8
	const iters = 15
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := bytes.Repeat([]byte(fmt.Sprintf("worker-%02d|", id)), 64)
			for i := 0; i < iters; i++ {
				if err := persistence.WriteFileAtomic(target, payload, 0o644); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent WriteFileAtomic error: %v", err)
	}

	finalData, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile final: %v", err)
	}
	if len(finalData) == 0 || !bytes.HasPrefix(finalData, []byte("worker-")) {
		t.Fatalf("corrupted final payload: len=%d", len(finalData))
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file after concurrent writes: %s", e.Name())
		}
	}
}

func TestGzipNBTAndJSONFileRoundTrip(t *testing.T) {
	dir := t.TempDir()

	root := nbt.NewCompound().
		Set("Version", nbt.Int(4790)).
		Set("Name", nbt.String("regionio-test"))

	nbtPath := filepath.Join(dir, "sample.dat")
	if err := persistence.WriteGzipNBTFileAtomic(nbtPath, root, 0o644); err != nil {
		t.Fatalf("WriteGzipNBTFileAtomic: %v", err)
	}
	decoded, err := persistence.ReadGzipNBTFile(nbtPath)
	if err != nil {
		t.Fatalf("ReadGzipNBTFile: %v", err)
	}
	if v, ok := persistence.IntTag(decoded, "Version"); !ok || v != 4790 {
		t.Fatalf("Version=%d ok=%v, want 4790", v, ok)
	}
	if s, ok := persistence.StringTag(decoded, "Name"); !ok || s != "regionio-test" {
		t.Fatalf("Name=%q ok=%v, want regionio-test", s, ok)
	}

	// Raw uncompressed named NBT must also decode cleanly.
	rawNamed := nbt.MarshalNamed("", root)
	decodedRaw, err := persistence.UnmarshalGzipNBT(rawNamed)
	if err != nil {
		t.Fatalf("UnmarshalGzipNBT raw: %v", err)
	}
	if s, _ := persistence.StringTag(decodedRaw, "Name"); s != "regionio-test" {
		t.Fatalf("raw Name=%q, want regionio-test", s)
	}

	// JSON atomic write & read.
	type sampleJSON struct {
		Title string `json:"title"`
		Count int    `json:"count"`
	}
	jsonPath := filepath.Join(dir, "sample.json")
	wantJSON := sampleJSON{Title: "RegionIO", Count: 42}
	if err := persistence.WriteJSONFileAtomic(jsonPath, wantJSON, 0o644); err != nil {
		t.Fatalf("WriteJSONFileAtomic: %v", err)
	}
	var gotJSON sampleJSON
	if err := persistence.ReadJSONFile(jsonPath, &gotJSON); err != nil {
		t.Fatalf("ReadJSONFile: %v", err)
	}
	if gotJSON != wantJSON {
		t.Fatalf("gotJSON=%+v, want %+v", gotJSON, wantJSON)
	}
}

func TestNBTHelpers(t *testing.T) {
	uuid := [16]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10}
	intArr := persistence.UUIDToNBTIntArray(uuid)
	gotUUID, ok := persistence.UUIDFromNBTIntArray(intArr)
	if !ok || gotUUID != uuid {
		t.Fatalf("UUID int-array round-trip failed: got=%x ok=%v", gotUUID, ok)
	}

	parsedStr, ok := persistence.ParseUUIDString("01234567-89ab-cdef-fedc-ba9876543210")
	if !ok || parsedStr != uuid {
		t.Fatalf("ParseUUIDString failed: got=%x ok=%v", parsedStr, ok)
	}

	c := nbt.NewCompound().
		Set("UUIDInt", intArr).
		Set("UUIDBytes", nbt.ByteArray(uuid[:])).
		Set("UUIDStr", nbt.String("01234567-89ab-cdef-fedc-ba9876543210")).
		Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(10.5), nbt.Double(64.0), nbt.Double(-22.25)}}).
		Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0.5), nbt.Double(-1.0), nbt.Double(10.0)}}).
		Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(90.5), nbt.Float(-15.0)}}).
		Set("block_pos", nbt.IntArray{12, 70, -8})

	for _, key := range []string{"UUIDInt", "UUIDBytes", "UUIDStr"} {
		if u, ok := persistence.UUIDField(c, key); !ok || u != uuid {
			t.Fatalf("UUIDField(%q) = %x, %v; want %x", key, u, ok, uuid)
		}
	}

	x, y, z, ok := persistence.ExtractVanillaPos(c)
	if !ok || x != 10.5 || y != 64.0 || z != -22.25 {
		t.Fatalf("ExtractVanillaPos = (%v,%v,%v,%v)", x, y, z, ok)
	}
	vx, vy, vz := persistence.ExtractVanillaMotion(c)
	if vx != 4000 || vy != -8000 || vz != 32767 {
		t.Fatalf("ExtractVanillaMotion = (%d,%d,%d), want (4000,-8000,32767)", vx, vy, vz)
	}
	yaw, pitch := persistence.ExtractVanillaRotation(c)
	if yaw != 90.5 || pitch != -15.0 {
		t.Fatalf("ExtractVanillaRotation = (%v,%v)", yaw, pitch)
	}
	bx, by, bz, ok := persistence.ExtractVanillaBlockPos(c)
	if !ok || bx != 12 || by != 70 || bz != -8 {
		t.Fatalf("ExtractVanillaBlockPos = (%d,%d,%d,%v)", bx, by, bz, ok)
	}

	// CustomName formats: plain, JSON object, JSON string, 26.1.2 compound.
	cases := []struct {
		tag  nbt.Tag
		want string
	}{
		{nbt.String("Rex"), "Rex"},
		{nbt.String(`{"text":"Buddy"}`), "Buddy"},
		{nbt.String(`"Quoted"`), "Quoted"},
		{nbt.NewCompound().Set("text", nbt.String("CompName")), "CompName"},
	}
	for _, tc := range cases {
		cn := nbt.NewCompound().Set("CustomName", tc.tag)
		if got := persistence.DecodeVanillaCustomName(cn); got != tc.want {
			t.Fatalf("DecodeVanillaCustomName(%T) = %q, want %q", tc.tag, got, tc.want)
		}
	}

	// Item compound round-trip (26.1.2 count + legacy Count).
	st := world.NewNamedItemStack("minecraft:diamond", 5)
	encItem := persistence.EncodeItemCompound(st)
	decItem := persistence.DecodeItemCompound(encItem)
	if decItem.ResolvedID() != "minecraft:diamond" || decItem.Count != 5 {
		t.Fatalf("DecodeItemCompound = %+v", decItem)
	}
	legacyItem := nbt.NewCompound().Set("id", nbt.String("iron_ingot")).Set("Count", nbt.Byte(12))
	decLegacy := persistence.DecodeItemCompound(legacyItem)
	if decLegacy.ResolvedID() != "minecraft:iron_ingot" || decLegacy.Count != 12 {
		t.Fatalf("legacy DecodeItemCompound = %+v", decLegacy)
	}

	if got := persistence.CanonicalResourceName("Stone"); got != "minecraft:stone" {
		t.Fatalf("CanonicalResourceName = %q", got)
	}
	if got := persistence.NormalizeDimension("the_nether"); got != world.DimensionNether {
		t.Fatalf("NormalizeDimension = %q", got)
	}
}

func TestWorldBorderSettingsRoundTrip(t *testing.T) {
	want := persistence.WorldBorderSettings{
		CenterX:        128.5,
		CenterZ:        -64.25,
		DamagePerBlock: 0.5,
		SafeZone:       10.0,
		WarningBlocks:  12,
		WarningTime:    30,
		Size:           1000.0,
		LerpTime:       6000,
		LerpTarget:     500.0,
	}
	got := persistence.WorldBorderSettingsFromNBT(want.ToNBT())
	if got != want {
		t.Fatalf("WorldBorderSettings round-trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}

	// Legacy PascalCase keys nested under data/world_border.
	legacy := nbt.NewCompound().Set("data", nbt.NewCompound().Set("world_border", nbt.NewCompound().
		Set("BorderCenterX", nbt.Double(50)).
		Set("BorderCenterZ", nbt.Double(-25)).
		Set("BorderSize", nbt.Double(256)).
		Set("BorderSizeLerpTime", nbt.Long(200)).
		Set("BorderSizeLerpTarget", nbt.Double(128))))
	decLegacy := persistence.WorldBorderSettingsFromNBT(legacy)
	if decLegacy.CenterX != 50 || decLegacy.CenterZ != -25 || decLegacy.Size != 256 || decLegacy.LerpTime != 200 || decLegacy.LerpTarget != 128 {
		t.Fatalf("legacy border decode mismatch: %+v", decLegacy)
	}

	if persistence.BorderStatusShrinking.Color() != 0xFF3030 || persistence.BorderStatusGrowing.String() != "growing" {
		t.Fatal("BorderStatus helper mismatch")
	}
}

func TestLevelDatRoundTripAndOldBackupFallback(t *testing.T) {
	dir := t.TempDir()
	defaults := map[string]string{
		"doDaylightCycle": "true",
		"keepInventory":   "false",
	}

	ld := persistence.DefaultLevelData(defaults)
	ld.LevelName = "RegionIO-Wave3"
	ld.Seed = 9876543210
	ld.SpawnX, ld.SpawnY, ld.SpawnZ = 16, 80, -32
	ld.SpawnAngle = 45.0
	ld.Time = 12345
	ld.DayTime = 6000
	ld.Difficulty = 3
	ld.DifficultyLocked = true
	ld.Raining = true
	ld.RainTime = 4200
	ld.GameRules["keepInventory"] = "true"
	ld.WorldBorder.Size = 2048

	if err := persistence.SaveLevelDatFile(dir, ld); err != nil {
		t.Fatalf("SaveLevelDatFile v1: %v", err)
	}

	loaded, exists, err := persistence.LoadLevelDatFile(dir, defaults)
	if err != nil || !exists {
		t.Fatalf("LoadLevelDatFile v1: exists=%v err=%v", exists, err)
	}
	if loaded.LevelName != ld.LevelName || loaded.Seed != ld.Seed ||
		loaded.SpawnX != 16 || loaded.SpawnY != 80 || loaded.SpawnZ != -32 ||
		loaded.Difficulty != 3 || !loaded.DifficultyLocked || !loaded.Raining ||
		loaded.GameRules["keepInventory"] != "true" || loaded.WorldBorder.Size != 2048 ||
		loaded.DataVersion != persistence.LevelDatDataVersion {
		t.Fatalf("loaded level.dat mismatch: %+v", loaded)
	}
	if persistence.CurrentWorldGeneratorVersion() != persistence.RegionIOGenVersion2612 {
		t.Fatalf("CurrentWorldGeneratorVersion=%d, want %d", persistence.CurrentWorldGeneratorVersion(), persistence.RegionIOGenVersion2612)
	}

	// Second save rotates v1 to level.dat_old.
	ld2 := ld
	ld2.LevelName = "RegionIO-Wave3-v2"
	ld2.Time = 99999
	if err := persistence.SaveLevelDatFile(dir, ld2); err != nil {
		t.Fatalf("SaveLevelDatFile v2: %v", err)
	}

	// Corrupt level.dat and verify fallback to level.dat_old (v1).
	if err := os.WriteFile(persistence.LevelDatPath(dir), []byte("corrupted-bytes"), 0o644); err != nil {
		t.Fatalf("corrupt level.dat: %v", err)
	}
	recovered, exists, err := persistence.LoadLevelDatFile(dir, defaults)
	if err != nil || !exists {
		t.Fatalf("fallback LoadLevelDatFile failed: exists=%v err=%v", exists, err)
	}
	if recovered.LevelName != "RegionIO-Wave3" || recovered.Time != 12345 {
		t.Fatalf("expected v1 recovery from level.dat_old, got name=%q time=%d", recovered.LevelName, recovered.Time)
	}
}

func TestForcedChunksRoundTripAndFiles(t *testing.T) {
	// Verify signed negative coordinate packing/unpacking.
	coords := [][2]int32{{-15, -3}, {-1, 0}, {0, 0}, {42, -99}, {1024, 2048}}
	for _, c := range coords {
		packed := persistence.PackChunkPosLong(c[0], c[1])
		cx, cz := persistence.UnpackChunkPosLong(packed)
		if cx != c[0] || cz != c[1] {
			t.Fatalf("Pack/Unpack (%d,%d) -> (%d,%d)", c[0], c[1], cx, cz)
		}
	}

	for _, compress := range []bool{true, false} {
		raw, err := persistence.MarshalForcedChunksNBT(coords, compress)
		if err != nil {
			t.Fatalf("MarshalForcedChunksNBT(compress=%v): %v", compress, err)
		}
		got, err := persistence.UnmarshalForcedChunksNBT(raw)
		if err != nil {
			t.Fatalf("UnmarshalForcedChunksNBT(compress=%v): %v", compress, err)
		}
		if !reflect.DeepEqual(got, coords) {
			t.Fatalf("forced chunks mismatch (compress=%v): got=%v want=%v", compress, got, coords)
		}
	}

	dir := t.TempDir()
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		if err := persistence.SaveForcedChunksFile(dir, dim, coords); err != nil {
			t.Fatalf("SaveForcedChunksFile(%s): %v", dim, err)
		}
		got, ok, err := persistence.LoadForcedChunksFile(dir, dim)
		if err != nil || !ok || !reflect.DeepEqual(got, coords) {
			t.Fatalf("LoadForcedChunksFile(%s): got=%v ok=%v err=%v", dim, got, ok, err)
		}
	}
}

func TestMigrateVanillaChunkNBT(t *testing.T) {
	// Pre-1.18 chunk wrapped under "Level" with legacy PascalCase keys.
	level := nbt.NewCompound().
		Set("xPos", nbt.Int(3)).
		Set("zPos", nbt.Int(-4)).
		Set("Status", nbt.String("full")).
		Set("LastUpdate", nbt.Long(555)).
		Set("InhabitedTime", nbt.Long(777)).
		Set("Sections", nbt.List{ElemID: nbt.TagCompound, Elems: []nbt.Tag{
			nbt.NewCompound().Set("Y", nbt.Byte(0)),
		}}).
		Set("TileEntities", nbt.List{ElemID: nbt.TagCompound, Elems: []nbt.Tag{
			nbt.NewCompound().Set("id", nbt.String("minecraft:bell")),
		}}).
		Set("TileTicks", nbt.List{ElemID: nbt.TagCompound}).
		Set("LiquidTicks", nbt.List{ElemID: nbt.TagCompound})

	legacyRoot := nbt.NewCompound().
		Set("DataVersion", nbt.Int(2730)).
		Set("Level", level)

	migrated, origVer, err := persistence.MigrateVanillaChunkNBT(legacyRoot)
	if err != nil {
		t.Fatalf("MigrateVanillaChunkNBT: %v", err)
	}
	if origVer != 2730 {
		t.Fatalf("origVer=%d, want 2730", origVer)
	}
	if dv, _ := persistence.IntTag(migrated, "DataVersion"); dv != persistence.LevelDatDataVersion {
		t.Fatalf("migrated DataVersion=%d, want %d", dv, persistence.LevelDatDataVersion)
	}
	if xPos, _ := persistence.IntTag(migrated, "xPos"); xPos != 3 {
		t.Fatalf("xPos=%d, want 3", xPos)
	}
	if _, ok := migrated.Get("sections"); !ok {
		t.Fatal("missing migrated sections key")
	}
	if _, ok := migrated.Get("block_entities"); !ok {
		t.Fatal("missing migrated block_entities key")
	}
	if _, ok := migrated.Get("block_ticks"); !ok {
		t.Fatal("missing migrated block_ticks key")
	}
	if _, ok := migrated.Get("fluid_ticks"); !ok {
		t.Fatal("missing migrated fluid_ticks key")
	}
	if _, hasLevel := migrated.Get("Level"); hasLevel {
		t.Fatal("legacy Level wrapper should be unwrapped")
	}
}

func TestPlayerDataAndMapDataFileIO(t *testing.T) {
	dir := t.TempDir()
	uuid := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

	// Non-existent player returns (zero, false, nil).
	if _, found, err := persistence.LoadPlayerDataFile(dir, uuid); err != nil || found {
		t.Fatalf("expected missing playerdata: found=%v err=%v", found, err)
	}

	pd := world.PlayerData{
		Dimension: world.DimensionOverworld,
		Pos:       [3]float64{12.5, 65.0, -4.5},
		Health:    18.0,
		FoodLevel: 19,
	}
	if err := persistence.SavePlayerDataFile(dir, uuid, pd); err != nil {
		t.Fatalf("SavePlayerDataFile: %v", err)
	}
	gotPD, found, err := persistence.LoadPlayerDataFile(dir, uuid)
	if err != nil || !found {
		t.Fatalf("LoadPlayerDataFile: found=%v err=%v", found, err)
	}
	if gotPD.Pos != pd.Pos || gotPD.Health != pd.Health || gotPD.FoodLevel != pd.FoodLevel {
		t.Fatalf("playerdata mismatch: got=%+v want=%+v", gotPD, pd)
	}

	// Map data files & idcounts.
	for _, id := range []int32{5, 0, 2} {
		m := nbt.NewCompound().
			Set("DataVersion", nbt.Int(persistence.LevelDatDataVersion)).
			Set("data", nbt.NewCompound().Set("scale", nbt.Byte(2)).Set("xCenter", nbt.Int(id*128)))
		if err := persistence.SaveMapNBTFile(dir, id, m); err != nil {
			t.Fatalf("SaveMapNBTFile(%d): %v", id, err)
		}
	}
	if err := persistence.SaveIDCountsFile(dir, 5); err != nil {
		t.Fatalf("SaveIDCountsFile: %v", err)
	}
	ids, err := persistence.ListMapFileIDs(dir)
	if err != nil {
		t.Fatalf("ListMapFileIDs: %v", err)
	}
	if !reflect.DeepEqual(ids, []int32{0, 2, 5}) {
		t.Fatalf("ListMapFileIDs = %v, want [0 2 5]", ids)
	}
	loadedMap, err := persistence.LoadMapNBTFile(dir, 2)
	if err != nil {
		t.Fatalf("LoadMapNBTFile(2): %v", err)
	}
	dataComp, ok := persistence.CompoundTag(loadedMap, "data")
	if !ok {
		t.Fatal("missing data compound in map_2.dat")
	}
	if xc, _ := persistence.IntTag(dataComp, "xCenter"); xc != 256 {
		t.Fatalf("map_2 xCenter=%d, want 256", xc)
	}
}

func TestBlockEntityNBTRoundTrips(t *testing.T) {
	// 1. BellBlockEntity.
	bell := &persistence.BellBlockEntity{Dimension: world.DimensionOverworld, X: 10, Y: 64, Z: -5}
	decBell, err := persistence.BellBlockEntityFromNBT(bell.ToNBT())
	if err != nil || decBell.X != 10 || decBell.Y != 64 || decBell.Z != -5 {
		t.Fatalf("Bell round-trip failed: %+v err=%v", decBell, err)
	}

	// 2. CampfireBlockEntity.
	var cf persistence.CampfireBlockEntity
	cf.ID = "minecraft:soul_campfire"
	cf.Dimension = world.DimensionNether
	cf.X, cf.Y, cf.Z = 4, 70, 9
	cf.Items[0] = world.NewNamedItemStack("minecraft:beef", 1)
	cf.CookingProgress[0] = 120
	cf.CookingTime[0] = 600
	decCF, ok := persistence.DecodeCampfireBlockEntityNBT(persistence.EncodeCampfireBlockEntityNBT(cf))
	if !ok || decCF.ID != "minecraft:soul_campfire" || decCF.Items[0].ResolvedID() != "minecraft:beef" || decCF.CookingProgress[0] != 120 || decCF.CookingTime[0] != 600 {
		t.Fatalf("Campfire round-trip failed: %+v ok=%v", decCF, ok)
	}

	// 3. ConduitBlockEntity.
	targetUUID := [16]byte{0xaa, 0xbb, 0xcc, 0xdd, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	cond := persistence.ConduitBlockEntity{
		ID:         "minecraft:conduit",
		Dimension:  world.DimensionOverworld,
		X:          -3,
		Y:          50,
		Z:          11,
		Active:     true,
		Hunting:    true,
		FrameCount: 42,
		TargetUUID: targetUUID,
		HasTarget:  true,
	}
	if cond.EffectRadius() != 96 {
		t.Fatalf("Conduit EffectRadius = %v, want 96", cond.EffectRadius())
	}
	decCond, ok := persistence.ConduitFromNBT(cond.ToNBT())
	if !ok || decCond.X != -3 || !decCond.HasTarget || decCond.TargetUUID != targetUUID {
		t.Fatalf("Conduit round-trip failed: %+v ok=%v", decCond, ok)
	}

	// 4. CopperGolemStatueBlockEntity.
	statue := &persistence.CopperGolemStatueBlockEntity{
		Dimension:  world.DimensionOverworld,
		X:          1,
		Y:          65,
		Z:          2,
		Pose:       "sitting",
		Stage:      world.CopperStageWeathered,
		Waxed:      true,
		CustomName: "GolemOne",
		EntityUUID: targetUUID,
		HasUUID:    true,
	}
	decStatue, ok := persistence.DecodeCopperGolemStatueBlockEntityNBT(persistence.EncodeCopperGolemStatueBlockEntityNBT(statue))
	if !ok || decStatue.Pose != "sitting" || decStatue.Stage != world.CopperStageWeathered || !decStatue.Waxed || decStatue.CustomName != "GolemOne" || !decStatue.HasUUID || decStatue.EntityUUID != targetUUID {
		t.Fatalf("CopperGolemStatue round-trip failed: %+v ok=%v", decStatue, ok)
	}

	// 5. BeehiveBlockEntity + 26 IGNORED_BEE_TAGS filtering.
	rawBeeData := nbt.NewCompound().
		Set("id", nbt.String("minecraft:bee")).
		Set("HasNectar", nbt.Byte(1)).
		Set("Health", nbt.Float(8.5)).
		Set("CustomTag", nbt.String("preserved")).
		// Transient tags that MUST be stripped:
		Set("Pos", nbt.List{ElemID: nbt.TagDouble}).
		Set("Motion", nbt.List{ElemID: nbt.TagDouble}).
		Set("UUID", persistence.UUIDToNBTIntArray(targetUUID)).
		Set("Air", nbt.Short(300)).
		Set("hive_pos", nbt.IntArray{1, 2, 3})

	flower := [3]int{15, 64, 15}
	hive := &persistence.BeehiveBlockEntity{
		Dimension: world.DimensionOverworld,
		X:         12,
		Y:         66,
		Z:         14,
		BlockName: "minecraft:beehive",
		FlowerPos: &flower,
		Occupants: []persistence.BeehiveOccupant{
			{
				TypeName:           "minecraft:bee",
				TicksInHive:        100,
				MinOccupationTicks: 2400,
				HasNectar:          true,
				Health:             8.5,
				EntityData:         rawBeeData,
			},
		},
	}
	hiveNBT := persistence.EncodeBeehiveBlockEntityNBT(hive)
	decHive, ok := persistence.DecodeBeehiveBlockEntityNBT(world.DimensionOverworld, hiveNBT)
	if !ok || len(decHive.Occupants) != 1 || decHive.FlowerPos == nil || *decHive.FlowerPos != flower {
		t.Fatalf("Beehive round-trip failed: %+v ok=%v", decHive, ok)
	}
	occ := decHive.Occupants[0]
	if !occ.HasNectar || occ.TicksInHive != 100 || occ.MinOccupationTicks != 2400 {
		t.Fatalf("Beehive occupant mismatch: %+v", occ)
	}
	if v, ok := persistence.StringTag(occ.EntityData, "CustomTag"); !ok || v != "preserved" {
		t.Fatalf("expected CustomTag preserved, got %q ok=%v", v, ok)
	}
	for _, stripped := range []string{"Pos", "Motion", "UUID", "Air", "hive_pos"} {
		if persistence.HasKey(occ.EntityData, stripped) {
			t.Fatalf("transient bee tag %q was NOT stripped", stripped)
		}
	}

	// 6. JukeboxBlockEntity + all 21 vanilla songs.
	songs := persistence.AllJukeboxSongs()
	if len(songs) != 21 {
		t.Fatalf("AllJukeboxSongs len=%d, want 21", len(songs))
	}
	pigstep, ok := persistence.JukeboxSongForItem("music_disc_pigstep")
	if !ok || pigstep.SongID != "minecraft:pigstep" || pigstep.ComparatorOutput != 13 {
		t.Fatalf("JukeboxSongForItem(pigstep) = %+v, %v", pigstep, ok)
	}
	if pigstep.HasFinished(pigstep.LengthInTicks() + persistence.JukeboxEndPaddingTicks - 1) {
		t.Fatal("song should not have finished 1 tick early")
	}
	if !pigstep.HasFinished(pigstep.LengthInTicks() + persistence.JukeboxEndPaddingTicks) {
		t.Fatal("song should have finished at LengthInTicks + 20")
	}

	jb := &persistence.JukeboxBlockEntity{
		Dimension:             world.DimensionOverworld,
		X:                     7,
		Y:                     64,
		Z:                     -9,
		RecordItem:            world.NewNamedItemStack("minecraft:music_disc_pigstep", 1),
		TicksSinceSongStarted: 120,
		Playing:               true,
	}
	if !jb.HasRecord() || !jb.IsPlaying() || jb.ComparatorSignal() != 13 || jb.RedstoneSignal() != 15 {
		t.Fatalf("Jukebox state mismatch: has=%v playing=%v cmp=%d rs=%d", jb.HasRecord(), jb.IsPlaying(), jb.ComparatorSignal(), jb.RedstoneSignal())
	}
	decJB, err := persistence.JukeboxBlockEntityFromNBT(jb.ToNBT())
	if err != nil || !decJB.HasRecord() || !decJB.IsPlaying() || decJB.TicksSinceSongStarted != 120 || decJB.ComparatorSignal() != 13 {
		t.Fatalf("Jukebox round-trip failed: %+v err=%v", decJB, err)
	}
}
