package world

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// incompressiblePayload builds a deterministic pseudo-random byte slice of size
// n that does not compress down to a tiny zlib block, allowing tests to force
// multi-sector Anvil records reliably.
func incompressiblePayload(seed uint64, n int) []byte {
	out := make([]byte, n)
	state := seed | 1
	for i := 0; i < n; i += 8 {
		// SplitMix64 step
		state += 0x9e3779b97f4a7c15
		z := state
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		z = z ^ (z >> 31)
		var buf [8]byte
		binary.LittleEndian.PutUint64(buf[:], z)
		copy(out[i:], buf[:])
	}
	return out
}

func TestRegionFileSectorReuseAndFileSizePlateau(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	var prevSector uint32
	for i := 0; i < 40; i++ {
		payload := []byte("chunk-revision-" + string(rune('a'+(i%26))) + "-" + string(rune('0'+(i/26))))
		if err := rf.WriteChunk(2, 3, payload); err != nil {
			t.Fatalf("WriteChunk iter %d: %v", i, err)
		}
		curSector := rf.offsets[locationIndex(2, 3)] >> 8
		if i > 0 && curSector == prevSector {
			t.Fatalf("iter %d: WriteChunk overwrote currently published sector %d in place", i, curSector)
		}
		prevSector = curSector

		got, err := rf.ReadChunk(2, 3)
		if err != nil {
			t.Fatalf("ReadChunk iter %d: %v", i, err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("iter %d: ReadChunk mismatch: got %q want %q", i, got, payload)
		}
	}

	info, err := os.Stat(filepath.Join(dir, "r.0.0.mca"))
	if err != nil {
		t.Fatalf("Stat region file: %v", err)
	}
	// 2 header sectors + 1 live chunk sector + 1 copy-on-write spare sector = 4 sectors.
	const wantSize = 4 * sectorSize
	if info.Size() != wantSize {
		t.Fatalf("region file size after 40 overwrites = %d bytes, want plateau at %d bytes", info.Size(), wantSize)
	}
}

func TestRegionFileMultiSectorReuseAndReopen(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}

	// Write 4 chunks, two 1-sector and two multi-sector (~10 KiB -> 3 sectors each).
	coords := [][2]int{{0, 0}, {1, 0}, {2, 0}, {3, 0}}
	sizes := []int{256, 10000, 512, 10000}
	latest := make([][]byte, len(coords))

	for round := 0; round < 12; round++ {
		for i, c := range coords {
			p := incompressiblePayload(uint64(round*100+i+1), sizes[i])
			prevLoc := rf.offsets[locationIndex(c[0], c[1])]
			if err := rf.WriteChunk(c[0], c[1], p); err != nil {
				t.Fatalf("round %d chunk %v WriteChunk: %v", round, c, err)
			}
			newLoc := rf.offsets[locationIndex(c[0], c[1])]
			if prevLoc != 0 {
				oldStart, oldEnd := int(prevLoc>>8), int(prevLoc>>8)+int(prevLoc&0xFF)
				newStart, newEnd := int(newLoc>>8), int(newLoc>>8)+int(newLoc&0xFF)
				if newStart < oldEnd && oldStart < newEnd {
					t.Fatalf("round %d chunk %v: new range [%d,%d) overlaps old published range [%d,%d)",
						round, c, newStart, newEnd, oldStart, oldEnd)
				}
			}
			latest[i] = p
		}
	}

	infoBefore, err := os.Stat(filepath.Join(dir, "r.0.0.mca"))
	if err != nil {
		t.Fatalf("Stat before reopen: %v", err)
	}
	// Header (2) + live (1+3+1+3=8) + COW slack (<=3) = at most 13 sectors.
	const maxExpectedSize = 14 * sectorSize
	if infoBefore.Size() > maxExpectedSize {
		t.Fatalf("file size grew beyond plateau: got %d bytes, want <= %d", infoBefore.Size(), maxExpectedSize)
	}

	if err := rf.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen and verify every chunk reads back identically and freed sectors are reused.
	rf2, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("reopen OpenRegion: %v", err)
	}
	defer rf2.Close()

	for i, c := range coords {
		got, err := rf2.ReadChunk(c[0], c[1])
		if err != nil {
			t.Fatalf("reopen ReadChunk %v: %v", c, err)
		}
		if !bytes.Equal(got, latest[i]) {
			t.Fatalf("reopen payload mismatch for chunk %v", c)
		}
	}

	for round := 12; round < 20; round++ {
		for i, c := range coords {
			p := incompressiblePayload(uint64(round*100+i+1), sizes[i])
			if err := rf2.WriteChunk(c[0], c[1], p); err != nil {
				t.Fatalf("post-reopen round %d chunk %v WriteChunk: %v", round, c, err)
			}
			latest[i] = p
		}
	}

	infoAfter, err := os.Stat(filepath.Join(dir, "r.0.0.mca"))
	if err != nil {
		t.Fatalf("Stat after reopen writes: %v", err)
	}
	if infoAfter.Size() > maxExpectedSize {
		t.Fatalf("file size grew after reopen writes: before=%d after=%d max=%d",
			infoBefore.Size(), infoAfter.Size(), maxExpectedSize)
	}
	for i, c := range coords {
		got, err := rf2.ReadChunk(c[0], c[1])
		if err != nil {
			t.Fatalf("final ReadChunk %v: %v", c, err)
		}
		if !bytes.Equal(got, latest[i]) {
			t.Fatalf("final payload mismatch for chunk %v", c)
		}
	}
}

func TestRegionFileVariableSizeChunkReuse(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	// Alternate a single chunk between 1-sector, 3-sector, and 2-sector payloads.
	pattern := []int{200, 10000, 5000}
	for iter := 0; iter < 30; iter++ {
		p := incompressiblePayload(uint64(iter+1), pattern[iter%len(pattern)])
		if err := rf.WriteChunk(4, 4, p); err != nil {
			t.Fatalf("iter %d WriteChunk: %v", iter, err)
		}
		got, err := rf.ReadChunk(4, 4)
		if err != nil {
			t.Fatalf("iter %d ReadChunk: %v", iter, err)
		}
		if !bytes.Equal(got, p) {
			t.Fatalf("iter %d payload mismatch", iter)
		}
	}

	info, err := os.Stat(filepath.Join(dir, "r.0.0.mca"))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	// Header (2) + at most 3 (live) + 3 (COW) = 8 sectors.
	if info.Size() > 8*sectorSize {
		t.Fatalf("variable-size overwrites failed to plateau: size = %d bytes, want <= %d", info.Size(), 8*sectorSize)
	}
}

func TestSaveDimensionChunkOverworldNoDoubleWrite(t *testing.T) {
	dir := t.TempDir()
	rootStore, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer rootStore.Close()

	diamond, ok := BlockStateByName("minecraft:diamond_block", nil)
	if !ok {
		t.Fatal("missing minecraft:diamond_block state")
	}
	ch := NewChunk(0, 0, BiomePlains)
	ch.SetBlock(3, 64, 5, diamond)

	if err := rootStore.SaveDimensionChunk(DimensionOverworld, ch); err != nil {
		t.Fatalf("SaveDimensionChunk(overworld): %v", err)
	}

	canonicalRegion := filepath.Join(dir, "dimensions", "minecraft", "overworld", "region", "r.0.0.mca")
	if _, err := os.Stat(canonicalRegion); err != nil {
		t.Fatalf("expected canonical Overworld region at %s: %v", canonicalRegion, err)
	}

	legacyRegion := filepath.Join(dir, "region", "r.0.0.mca")
	if _, err := os.Stat(legacyRegion); !os.IsNotExist(err) {
		t.Fatalf("expected no double-write to legacy root region %s, stat err = %v", legacyRegion, err)
	}

	loaded, err := rootStore.LoadDimensionChunk(DimensionOverworld, 0, 0)
	if err != nil {
		t.Fatalf("LoadDimensionChunk(overworld): %v", err)
	}
	if loaded.GetBlock(3, 64, 5) != diamond {
		t.Fatalf("loaded block = %d, want diamond (%d)", loaded.GetBlock(3, 64, 5), diamond)
	}

	// Reading an absent chunk must not spuriously create a legacy root region file.
	if _, err := rootStore.LoadDimensionChunk(DimensionOverworld, 1, 1); !errors.Is(err, ErrChunkNotFound) {
		t.Fatalf("absent chunk err = %v, want ErrChunkNotFound", err)
	}
	if _, err := os.Stat(legacyRegion); !os.IsNotExist(err) {
		t.Fatalf("read miss spuriously created legacy root region %s (stat err = %v)", legacyRegion, err)
	}
}

func TestLoadDimensionChunkOverworldLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	rootStore, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer rootStore.Close()

	gold, ok := BlockStateByName("minecraft:gold_block", nil)
	if !ok {
		t.Fatal("missing minecraft:gold_block state")
	}
	emerald, ok := BlockStateByName("minecraft:emerald_block", nil)
	if !ok {
		t.Fatal("missing minecraft:emerald_block state")
	}

	// Seed a legacy chunk directly in <worldDir>/region/.
	legacy := NewChunk(2, 3, BiomePlains)
	legacy.SetBlock(1, 70, 2, gold)
	if err := rootStore.SaveChunk(legacy); err != nil {
		t.Fatalf("SaveChunk legacy: %v", err)
	}

	loaded, err := rootStore.LoadDimensionChunk(DimensionOverworld, 2, 3)
	if err != nil {
		t.Fatalf("LoadDimensionChunk fallback: %v", err)
	}
	if loaded.GetBlock(1, 70, 2) != gold {
		t.Fatalf("fallback block = %d, want gold (%d)", loaded.GetBlock(1, 70, 2), gold)
	}

	// Saving an update via SaveDimensionChunk writes to dimensions/minecraft/overworld
	// and shadows the legacy chunk on subsequent loads.
	updated := NewChunk(2, 3, BiomePlains)
	updated.SetBlock(1, 70, 2, emerald)
	if err := rootStore.SaveDimensionChunk(DimensionOverworld, updated); err != nil {
		t.Fatalf("SaveDimensionChunk update: %v", err)
	}
	reloaded, err := rootStore.LoadDimensionChunk(DimensionOverworld, 2, 3)
	if err != nil {
		t.Fatalf("LoadDimensionChunk after update: %v", err)
	}
	if reloaded.GetBlock(1, 70, 2) != emerald {
		t.Fatalf("updated block = %d, want emerald (%d)", reloaded.GetBlock(1, 70, 2), emerald)
	}
}

func TestStoreDimensionStoresConsolidatedAndDoubleCloseSafe(t *testing.T) {
	dir := t.TempDir()
	rootStore, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	for _, dim := range []string{DimensionOverworld, DimensionNether, DimensionEnd} {
		ds, err := rootStore.DimensionStore(dim)
		if err != nil || ds == nil {
			t.Fatalf("DimensionStore(%s): ds=%v err=%v", dim, ds, err)
		}
	}
	rootStore.dimMu.Lock()
	count := len(rootStore.dimStores)
	rootStore.dimMu.Unlock()
	if count != 3 {
		t.Fatalf("expected 3 consolidated dimStores on rootStore, got %d", count)
	}

	if err := rootStore.Close(); err != nil {
		t.Fatalf("first Store.Close: %v", err)
	}
	if err := rootStore.Close(); err != nil {
		t.Fatalf("second Store.Close: %v", err)
	}
	rootStore.dimMu.Lock()
	remaining := len(rootStore.dimStores)
	rootStore.dimMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected dimStores cleared after Close, got %d", remaining)
	}
	if err := (*Store)(nil).Close(); err != nil {
		t.Fatalf("nil Store.Close: %v", err)
	}
}

func TestCacheClosePurgesAllSubsystemMaps(t *testing.T) {
	c1 := NewCache(-1, GenerateFlat)
	c2 := NewCache(-1, GenerateFlat)

	populate := func(c *Cache) {
		c.SetBellRingListener(func(x, y, z int, dir string) {})
		_ = c.BlockUpdates()
		c.RegisterPortalPOI(BlockPos{X: 1, Y: 64, Z: 1}, PortalAxisX)
		_ = c.getSculkTracker()
		_ = c.fluidRules()
		_ = c.farmingState()
		_ = c.fireState()
		c.SetNoteBlockPlayListener(func(x, y, z, note int, instrument string) {})
		_ = c.getObserverTracker()
		_ = c.pistonTracker()
		c.SetPistonBlockEventListener(func(BlockPos, bool, byte, string) {})
		c.SetPistonMoveEntitiesListener(func(BlockPos, string, bool, []BlockPos, []uint16) {})
		c.SetPistonDestroyBlockListener(func(BlockPos, uint16) {})
		c.SetCopperChestOpenCount(2, 64, 3, 1)
		c.storeCommandBlockEntity(1, 64, 1, CommandBlockEntityData{Command: "say hi"})
		c.SetCommandBlockExecutor(func(x, y, z int, command, customName string) (int, string) { return 1, "" })
		c.SetCommandBlockGameTimeProvider(func() int64 { return 10 })
		c.SetMaxCommandChainLength(64)
		c.sub.mu.Lock()
		c.sub.commandBlockAutoTick = 5
		c.sub.jigsawBlockEntities = map[[3]int]JigsawBlockEntityData{{3, 64, 3}: {Name: "minecraft:empty"}}
		c.sub.savedStructures = map[string]SavedStructureTemplate{"minecraft:test": {Name: "minecraft:test"}}
		c.sub.mu.Unlock()
		c.storeStructureBlockEntity(2, 64, 2, StructureBlockEntityData{Name: "minecraft:test"})
		c.SetPressurePlateEntityCounter(func(x, y, z int) int { return 0 })
		c.SetButtonProjectileCheck(func(x, y, z int) bool { return false })
		c.SetTripwireEntityCheck(TripwireEntityCheckFunc(func(x, y, z int) bool { return false }))
		c.SetComparatorSignalProvider(func(x, y, z int) int { return 0 })
		c.SetJukeboxPowerProvider(func(x, y, z int) int { return 0 })
		c.SetDispenserFireListener(func(x, y, z int, isDropper bool) {})
		c.SetCrafterFireListener(func(x, y, z int) {})
		c.SetRailPowerChangeListener(func(x, y, z int, railName string, powered bool) {})
		c.SetDaylightContextProvider(DaylightContextProvider(func() (int64, bool, bool) { return 0, false, false }))
		c.SetTrappedChestOpenCount(4, 64, 5, 2)
		_ = c.torchTracker()
		_ = c.tntState()
		_ = c.snowRules()
	}

	populate(c1)
	populate(c2)

	assertHasEntries := func(c *Cache, want bool, label string) {
		t.Helper()
		checks := []struct {
			name string
			got  bool
		}{
			{"scheduler", c.sub.scheduler.Load() != nil},
			{"portalPOIs", c.sub.portalPOIs.Load() != nil},
			{"farming", c.sub.farming.Load() != nil},
			{"fire", c.sub.fire.Load() != nil},
			{"fluidRules", c.sub.fluidRules.Load() != nil},
			{"observer", c.sub.observer.Load() != nil},
			{"piston", c.sub.piston.Load() != nil},
			{"torch", c.sub.torch.Load() != nil},
			{"sculk", c.sub.sculk.Load() != nil},
			{"snowRules", c.sub.snowRules.Load() != nil},
			{"tnt", c.sub.tnt.Load() != nil},
		}
		c.sub.mu.RLock()
		checks = append(checks,
			struct {
				name string
				got  bool
			}{"bellRingListener", c.sub.bellRingListener != nil},
			struct {
				name string
				got  bool
			}{"noteBlockListener", c.sub.noteBlockListener != nil},
			struct {
				name string
				got  bool
			}{"pistonBlockEventHandler", c.sub.pistonBlockEventHandler != nil},
			struct {
				name string
				got  bool
			}{"pistonMoveEntitiesHandler", c.sub.pistonMoveEntitiesHandler != nil},
			struct {
				name string
				got  bool
			}{"pistonDestroyBlockHandler", c.sub.pistonDestroyBlockHandler != nil},
			struct {
				name string
				got  bool
			}{"commandBlockExecutor", c.sub.commandBlockExecutor != nil},
			struct {
				name string
				got  bool
			}{"commandBlockGameTimeGetter", c.sub.commandBlockGameTimeGetter != nil},
			struct {
				name string
				got  bool
			}{"commandBlockChainLimitSet", c.sub.commandBlockChainLimitSet},
			struct {
				name string
				got  bool
			}{"commandBlockAutoTick", c.sub.commandBlockAutoTick != 0},
			struct {
				name string
				got  bool
			}{"pressurePlateCounter", c.sub.pressurePlateCounter != nil},
			struct {
				name string
				got  bool
			}{"buttonProjectileCheck", c.sub.buttonProjectileCheck != nil},
			struct {
				name string
				got  bool
			}{"tripwireEntityCheck", c.sub.tripwireEntityCheck != nil},
			struct {
				name string
				got  bool
			}{"comparatorSignalProvider", c.sub.comparatorSignalProvider != nil},
			struct {
				name string
				got  bool
			}{"jukeboxPowerProvider", c.sub.jukeboxPowerProvider != nil},
			struct {
				name string
				got  bool
			}{"dispenserFireListener", c.sub.dispenserFireListener != nil},
			struct {
				name string
				got  bool
			}{"crafterFireListener", c.sub.crafterFireListener != nil},
			struct {
				name string
				got  bool
			}{"railPowerChangeListener", c.sub.railPowerChangeListener != nil},
			struct {
				name string
				got  bool
			}{"daylightContextProvider", c.sub.daylightContextProvider != nil},
			struct {
				name string
				got  bool
			}{"copperChestOpenCounts", len(c.sub.copperChestOpenCounts) > 0},
			struct {
				name string
				got  bool
			}{"trappedChestOpenCounts", len(c.sub.trappedChestOpenCounts) > 0},
			struct {
				name string
				got  bool
			}{"commandBlockEntities", len(c.sub.commandBlockEntities) > 0},
			struct {
				name string
				got  bool
			}{"structureBlockEntities", len(c.sub.structureBlockEntities) > 0},
			struct {
				name string
				got  bool
			}{"jigsawBlockEntities", len(c.sub.jigsawBlockEntities) > 0},
			struct {
				name string
				got  bool
			}{"savedStructures", len(c.sub.savedStructures) > 0},
		)
		c.sub.mu.RUnlock()

		for _, chk := range checks {
			if chk.got != want {
				t.Errorf("%s: sub.%s present = %v, want %v", label, chk.name, chk.got, want)
			}
		}
	}

	assertHasEntries(c1, true, "before c1.Close (c1)")
	assertHasEntries(c2, true, "before c1.Close (c2)")

	c1.Close()
	assertHasEntries(c1, false, "after c1.Close (c1)")
	assertHasEntries(c2, true, "after c1.Close (c2 preserved)")

	// Double-close and nil-close must not panic.
	c1.Close()
	(*Cache)(nil).Close()

	c2.Close()
	assertHasEntries(c2, false, "after c2.Close (c2)")
}

func TestCacheBellRingListenerConcurrentRaceSafe(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := NewCache(-1, GenerateFlat)
			defer c.Close()
			for j := 0; j < 25; j++ {
				c.SetBellRingListener(func(x, y, z int, dir string) {})
				c.notifyBellRung(0, 64, 0, "north")
				c.SetBellRingListener(nil)
			}
		}()
	}
	wg.Wait()
}
