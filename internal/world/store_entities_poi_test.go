package world

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"regionio/internal/nbt"
)

func assertNoTmpFilesInDir(t *testing.T, root string) {
	t.Helper()
	if err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".tmp") || strings.Contains(d.Name(), ".tmp.") {
			t.Errorf("leftover temp file: %s", p)
		}
		return nil
	}); err != nil {
		t.Fatalf("WalkDir(%s): %v", root, err)
	}
}

func TestStoreEntitiesNBTRoundTripAndVanillaSchema(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Absent chunk returns found=false without creating entities/ directory.
	if got, found, err := store.LoadChunkEntitiesNBT(0, 0); err != nil || found || len(got) != 0 {
		t.Fatalf("absent entity chunk = (%v, %v, %v), want (nil, false, nil)", got, found, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "entities")); !os.IsNotExist(err) {
		t.Fatalf("expected entities/ directory not to be created on read miss")
	}

	wolf := nbt.NewCompound().
		Set("id", nbt.String("minecraft:wolf")).
		Set("UUID", nbt.IntArray{1, 2, 3, 4}).
		Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(4.5), nbt.Double(65.0), nbt.Double(8.5)}}).
		Set("Health", nbt.Float(20.0)).
		Set("Sitting", nbt.Byte(1))

	sheep := nbt.NewCompound().
		Set("id", nbt.String("minecraft:sheep")).
		Set("UUID", nbt.IntArray{5, 6, 7, 8}).
		Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(-20.5), nbt.Double(70.0), nbt.Double(-5.5)}}).
		Set("Color", nbt.Byte(11)).
		Set("Sheared", nbt.Byte(1))

	if err := store.SaveChunkEntitiesNBT(0, 0, []nbt.Compound{*wolf}); err != nil {
		t.Fatalf("SaveChunkEntitiesNBT(0,0): %v", err)
	}
	if err := store.SaveChunkEntitiesNBT(-2, -1, []nbt.Compound{*sheep}); err != nil {
		t.Fatalf("SaveChunkEntitiesNBT(-2,-1): %v", err)
	}

	chunks, err := store.ListEntityChunks()
	if err != nil {
		t.Fatalf("ListEntityChunks: %v", err)
	}
	if len(chunks) != 2 || chunks[0] != [2]int32{-2, -1} || chunks[1] != [2]int32{0, 0} {
		t.Fatalf("ListEntityChunks = %v, want [[-2 -1] [0 0]]", chunks)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	assertNoTmpFilesInDir(t, dir)

	// Inspect raw Anvil entities/r.0.0.mca NBT structure directly to prove Vanilla 26.1.2 format.
	rf, err := OpenRegion(filepath.Join(dir, "entities"), 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion entities r.0.0.mca: %v", err)
	}
	raw, err := rf.ReadChunk(0, 0)
	_ = rf.Close()
	if err != nil {
		t.Fatalf("ReadChunk(0,0): %v", err)
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		t.Fatalf("UnmarshalNamed: %v", err)
	}
	root := tag.(*nbt.Compound)
	if dv, ok := root.Get("DataVersion"); !ok || dv.(nbt.Int) != nbt.Int(CurrentDataVersion) {
		t.Fatalf("DataVersion = %v (ok=%v), want %d", dv, ok, CurrentDataVersion)
	}
	posTag, ok := root.Get("Position")
	if !ok {
		t.Fatalf("missing Position tag in entities/r.0.0.mca")
	}
	posArr := posTag.(nbt.IntArray)
	if len(posArr) != 2 || posArr[0] != 0 || posArr[1] != 0 {
		t.Fatalf("Position = %v, want [0 0]", posArr)
	}
	entListTag, ok := root.Get("Entities")
	if !ok {
		t.Fatalf("missing Entities list tag")
	}
	entList := entListTag.(nbt.List)
	if len(entList.Elems) != 1 {
		t.Fatalf("Entities len = %d, want 1", len(entList.Elems))
	}

	// Reopen store and verify full load across positive and negative regions.
	store2, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore reopen: %v", err)
	}
	defer store2.Close()

	got0, found0, err := store2.LoadChunkEntitiesNBT(0, 0)
	if err != nil || !found0 || len(got0) != 1 {
		t.Fatalf("LoadChunkEntitiesNBT(0,0) = (len=%d, found=%v, err=%v)", len(got0), found0, err)
	}
	if idTag, _ := got0[0].Get("id"); idTag != nbt.String("minecraft:wolf") {
		t.Fatalf("chunk (0,0) entity id = %v, want minecraft:wolf", idTag)
	}

	gotNeg, foundNeg, err := store2.LoadChunkEntitiesNBT(-2, -1)
	if err != nil || !foundNeg || len(gotNeg) != 1 {
		t.Fatalf("LoadChunkEntitiesNBT(-2,-1) = (len=%d, found=%v, err=%v)", len(gotNeg), foundNeg, err)
	}
	if idTag, _ := gotNeg[0].Get("id"); idTag != nbt.String("minecraft:sheep") {
		t.Fatalf("chunk (-2,-1) entity id = %v, want minecraft:sheep", idTag)
	}
	if _, err := os.Stat(filepath.Join(dir, "entities", "r.-1.-1.mca")); err != nil {
		t.Fatalf("expected entities/r.-1.-1.mca: %v", err)
	}
}

func TestStoreEntitiesPreservesFallingBlocksWithSaveChunk(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	// 1. Save a non-falling_block entity via SaveChunkEntitiesNBT.
	wolf := nbt.NewCompound().
		Set("id", nbt.String("minecraft:wolf")).
		Set("UUID", nbt.IntArray{11, 22, 33, 44})
	if err := store.SaveChunkEntitiesNBT(1, 2, []nbt.Compound{*wolf}); err != nil {
		t.Fatalf("SaveChunkEntitiesNBT: %v", err)
	}

	// 2. SaveChunk with a persisted falling_block in the same chunk must preserve the wolf!
	ch := NewChunk(1, 2, BiomePlains)
	ch.persistedFallingBlocks = []FallingBlockEntitySnapshot{
		{
			BlockState: StateSand,
			X:          20.5,
			Y:          70.0,
			Z:          35.5,
			Time:       5,
			DropItem:   true,
		},
	}
	if err := store.SaveChunk(ch); err != nil {
		t.Fatalf("SaveChunk: %v", err)
	}

	ents, found, err := store.LoadChunkEntitiesNBT(1, 2)
	if err != nil || !found {
		t.Fatalf("LoadChunkEntitiesNBT: found=%v err=%v", found, err)
	}
	if len(ents) != 2 {
		t.Fatalf("expected 2 entities (wolf + falling_block), got %d", len(ents))
	}

	loadedCh, err := store.LoadChunk(1, 2)
	if err != nil {
		t.Fatalf("LoadChunk: %v", err)
	}
	if len(loadedCh.persistedFallingBlocks) != 1 || loadedCh.persistedFallingBlocks[0].BlockState != StateSand {
		t.Fatalf("loaded chunk falling blocks = %+v, want 1 sand falling_block", loadedCh.persistedFallingBlocks)
	}
}

func TestStorePOIRoundTripAndVanillaSchema(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if got, found, err := store.LoadChunkPOIs(0, 0); err != nil || found || len(got) != 0 {
		t.Fatalf("absent POI chunk = (%v, %v, %v), want (nil, false, nil)", got, found, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "poi")); !os.IsNotExist(err) {
		t.Fatalf("expected poi/ directory not to be created on read miss")
	}

	records := []POIRecord{
		{X: 3, Y: -20, Z: 5, Type: "minecraft:nether_portal", FreeTickets: 0},
		{X: 4, Y: 64, Z: 6, Type: "minecraft:home", FreeTickets: 1},
		{X: 8, Y: 65, Z: 9, Type: "minecraft:librarian", FreeTickets: 0},
		{X: 10, Y: 70, Z: 12, Type: "minecraft:beehive", FreeTickets: 0},
		{X: 12, Y: 80, Z: 14, Type: "minecraft:lodestone", FreeTickets: 0},
		{X: 13, Y: 81, Z: 14, Type: "minecraft:lightning_rod", FreeTickets: 0},
	}
	if err := store.SaveChunkPOIs(0, 0, records); err != nil {
		t.Fatalf("SaveChunkPOIs(0,0): %v", err)
	}
	if err := store.SaveChunkPOIs(-1, 2, []POIRecord{
		{X: -5, Y: 64, Z: 34, Type: "minecraft:armorer", FreeTickets: 1},
	}); err != nil {
		t.Fatalf("SaveChunkPOIs(-1,2): %v", err)
	}

	poiChunks, err := store.ListPOIChunks()
	if err != nil {
		t.Fatalf("ListPOIChunks: %v", err)
	}
	if len(poiChunks) != 2 || poiChunks[0] != [2]int32{-1, 2} || poiChunks[1] != [2]int32{0, 0} {
		t.Fatalf("ListPOIChunks = %v, want [[-1 2] [0 0]]", poiChunks)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	assertNoTmpFilesInDir(t, dir)

	// Inspect raw Vanilla poi/r.0.0.mca NBT schema directly.
	rf, err := OpenRegion(filepath.Join(dir, "poi"), 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion poi r.0.0.mca: %v", err)
	}
	raw, err := rf.ReadChunk(0, 0)
	_ = rf.Close()
	if err != nil {
		t.Fatalf("ReadChunk(0,0): %v", err)
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		t.Fatalf("UnmarshalNamed: %v", err)
	}
	root := tag.(*nbt.Compound)
	if dv, ok := root.Get("DataVersion"); !ok || dv.(nbt.Int) != nbt.Int(CurrentDataVersion) {
		t.Fatalf("POI DataVersion = %v, want %d", dv, CurrentDataVersion)
	}
	secTag, ok := root.Get("Sections")
	if !ok {
		t.Fatalf("POI root missing Sections compound")
	}
	sections := secTag.(*nbt.Compound)
	// Y=-20 -> section -2; Y=64..70 -> section 4; Y=80..81 -> section 5.
	for _, wantSec := range []string{"-2", "4", "5"} {
		sRaw, has := sections.Get(wantSec)
		if !has {
			t.Fatalf("missing section %q in POI Sections (keys=%v)", wantSec, sections.Keys())
		}
		sc := sRaw.(*nbt.Compound)
		if validTag, ok := sc.Get("Valid"); !ok || validTag.(nbt.Byte) != 1 {
			t.Fatalf("section %q Valid = %v, want Byte(1)", wantSec, validTag)
		}
		recsTag, ok := sc.Get("Records")
		if !ok {
			t.Fatalf("section %q missing Records list", wantSec)
		}
		recs := recsTag.(nbt.List)
		if len(recs.Elems) == 0 {
			t.Fatalf("section %q has empty Records", wantSec)
		}
		firstRec := recs.Elems[0].(*nbt.Compound)
		if _, hasPos := firstRec.Get("pos"); !hasPos {
			t.Fatalf("POI record missing pos IntArray")
		}
		if _, hasType := firstRec.Get("type"); !hasType {
			t.Fatalf("POI record missing type String")
		}
		if _, hasFT := firstRec.Get("free_tickets"); !hasFT {
			t.Fatalf("POI record missing free_tickets Int")
		}
	}

	// Reopen and verify all records round-tripped identically.
	store2, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore reopen: %v", err)
	}
	defer store2.Close()

	loaded, found, err := store2.LoadChunkPOIs(0, 0)
	if err != nil || !found {
		t.Fatalf("LoadChunkPOIs(0,0): found=%v err=%v", found, err)
	}
	if len(loaded) != len(records) {
		t.Fatalf("loaded POI count = %d, want %d", len(loaded), len(records))
	}
	for i := range records {
		if loaded[i] != records[i] {
			t.Fatalf("record[%d] = %+v, want %+v", i, loaded[i], records[i])
		}
	}
}

func TestStorePerDimensionEntitiesAndPOIsAndCloseCleanup(t *testing.T) {
	dir := t.TempDir()
	rootStore, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Overworld -> entities/, poi/
	// Nether    -> DIM-1/entities/, DIM-1/poi/
	// End       -> DIM1/entities/, DIM1/poi/
	dims := []struct {
		dim       string
		entityID  string
		poiType   string
		expectSub string
	}{
		{DimensionOverworld, "minecraft:wolf", "minecraft:home", ""},
		{DimensionNether, "minecraft:magma_cube", "minecraft:nether_portal", "DIM-1"},
		{DimensionEnd, "minecraft:shulker", "minecraft:lodestone", "DIM1"},
	}

	for _, tc := range dims {
		ds, err := rootStore.AnvilDimensionStore(tc.dim, true)
		if err != nil || ds == nil {
			t.Fatalf("AnvilDimensionStore(%s): ds=%v err=%v", tc.dim, ds, err)
		}
		ent := nbt.NewCompound().
			Set("id", nbt.String(tc.entityID)).
			Set("UUID", nbt.IntArray{1, 2, 3, 4})
		if err := ds.SaveChunkEntitiesNBT(0, 0, []nbt.Compound{*ent}); err != nil {
			t.Fatalf("SaveChunkEntitiesNBT(%s): %v", tc.dim, err)
		}
		if err := ds.SaveChunkPOIs(0, 0, []POIRecord{
			{X: 5, Y: 64, Z: 5, Type: tc.poiType, FreeTickets: 0},
		}); err != nil {
			t.Fatalf("SaveChunkPOIs(%s): %v", tc.dim, err)
		}
	}

	if err := rootStore.Close(); err != nil {
		t.Fatalf("rootStore.Close: %v", err)
	}
	// Double-close must remain safe.
	if err := rootStore.Close(); err != nil {
		t.Fatalf("second rootStore.Close: %v", err)
	}
	assertNoTmpFilesInDir(t, dir)

	// Confirm exact Vanilla paths exist on disk.
	for _, tc := range dims {
		entPath := filepath.Join(dir, tc.expectSub, "entities", "r.0.0.mca")
		poiPath := filepath.Join(dir, tc.expectSub, "poi", "r.0.0.mca")
		if _, err := os.Stat(entPath); err != nil {
			t.Fatalf("expected %s to exist: %v", entPath, err)
		}
		if _, err := os.Stat(poiPath); err != nil {
			t.Fatalf("expected %s to exist: %v", poiPath, err)
		}
	}

	// Reopen and verify each dimension loads its own entities and POIs cleanly.
	reopen, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore reopen: %v", err)
	}
	defer reopen.Close()
	for _, tc := range dims {
		ds, err := reopen.AnvilDimensionStore(tc.dim, false)
		if err != nil || ds == nil {
			t.Fatalf("reopen AnvilDimensionStore(%s): ds=%v err=%v", tc.dim, ds, err)
		}
		ents, foundE, err := ds.LoadChunkEntitiesNBT(0, 0)
		if err != nil || !foundE || len(ents) != 1 {
			t.Fatalf("%s entities = (len=%d, found=%v, err=%v)", tc.dim, len(ents), foundE, err)
		}
		if gotID, _ := ents[0].Get("id"); gotID != nbt.String(tc.entityID) {
			t.Fatalf("%s entity id = %v, want %s", tc.dim, gotID, tc.entityID)
		}
		pois, foundP, err := ds.LoadChunkPOIs(0, 0)
		if err != nil || !foundP || len(pois) != 1 || pois[0].Type != tc.poiType {
			t.Fatalf("%s pois = (%+v, found=%v, err=%v), want %s", tc.dim, pois, foundP, err, tc.poiType)
		}
	}
}

func TestStoreEntitiesAndPOIsConcurrentRaceFree(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		cx := int32(i)
		wg.Add(1)
		go func(cx int32) {
			defer wg.Done()
			ent := nbt.NewCompound().
				Set("id", nbt.String("minecraft:sheep")).
				Set("UUID", nbt.IntArray{cx, 1, 2, 3})
			if err := store.SaveChunkEntitiesNBT(cx, 0, []nbt.Compound{*ent}); err != nil {
				t.Errorf("SaveChunkEntitiesNBT(%d,0): %v", cx, err)
			}
			if _, _, err := store.LoadChunkEntitiesNBT(cx, 0); err != nil {
				t.Errorf("LoadChunkEntitiesNBT(%d,0): %v", cx, err)
			}
			if err := store.SaveChunkPOIs(cx, 0, []POIRecord{
				{X: cx*16 + 2, Y: 64, Z: 2, Type: "minecraft:home", FreeTickets: 1},
			}); err != nil {
				t.Errorf("SaveChunkPOIs(%d,0): %v", cx, err)
			}
			if _, _, err := store.LoadChunkPOIs(cx, 0); err != nil {
				t.Errorf("LoadChunkPOIs(%d,0): %v", cx, err)
			}
		}(cx)
	}
	wg.Wait()

	entChunks, err := store.ListEntityChunks()
	if err != nil || len(entChunks) != 8 {
		t.Fatalf("ListEntityChunks = (%d, %v), want 8", len(entChunks), err)
	}
	poiChunks, err := store.ListPOIChunks()
	if err != nil || len(poiChunks) != 8 {
		t.Fatalf("ListPOIChunks = (%d, %v), want 8", len(poiChunks), err)
	}
}
