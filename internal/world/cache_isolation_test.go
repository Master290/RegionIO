package world

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// TestTwoCachesSubsystemsIsolatedConcurrent verifies under -race that two
// independent Cache+Store instances operating concurrently at identical world
// coordinates never leak callbacks, block entity state, gamerules, saved
// structure templates, or global moving-piston counters into each other, and
// that Close() releases all per-cache state without leaking.
func TestTwoCachesSubsystemsIsolatedConcurrent(t *testing.T) {
	store1, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore(1): %v", err)
	}
	defer store1.Close()

	store2, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore(2): %v", err)
	}
	defer store2.Close()

	c1 := NewCacheWithLimit(-1, GenerateFlat, store1, 64)
	c2 := NewCacheWithLimit(-1, GenerateFlat, store2, 64)

	var (
		bell1, bell2         atomic.Int64
		note1, note2         atomic.Int64
		cmd1, cmd2           atomic.Int64
		pistonEv1, pistonEv2 atomic.Int64
	)

	// Configure divergent callbacks and gamerules on c1 vs c2.
	c1.SetBellRingListener(func(x, y, z int, dir string) { bell1.Add(1) })
	c2.SetBellRingListener(func(x, y, z int, dir string) { bell2.Add(1) })

	c1.SetNoteBlockPlayListener(func(x, y, z, note int, instrument string) { note1.Add(1) })
	c2.SetNoteBlockPlayListener(func(x, y, z, note int, instrument string) { note2.Add(1) })

	c1.SetCommandBlockExecutor(func(x, y, z int, cmd, name string) (int, string) {
		cmd1.Add(1)
		return 1, "world1:" + cmd
	})
	c2.SetCommandBlockExecutor(func(x, y, z int, cmd, name string) (int, string) {
		cmd2.Add(1)
		return 2, "world2:" + cmd
	})

	c1.SetPistonBlockEventListener(func(pos BlockPos, sticky bool, action byte, facing string) { pistonEv1.Add(1) })
	c2.SetPistonBlockEventListener(func(pos BlockPos, sticky bool, action byte, facing string) { pistonEv2.Add(1) })

	// Divergent daylight and tripwire providers (previously leaked via package-level vars).
	c1.SetDaylightContextProvider(func() (int64, bool, bool) { return 6000, false, false })
	c2.SetDaylightContextProvider(func() (int64, bool, bool) { return 18000, true, true })
	c1.SetTripwireEntityCheck(func(x, y, z int) bool { return true })
	c2.SetTripwireEntityCheck(func(x, y, z int) bool { return false })

	// Divergent gamerules & per-cache trackers.
	c1.SetDoFireTick(true)
	c2.SetDoFireTick(false)
	c1.SetRandomTickSpeed(7)
	c2.SetRandomTickSpeed(0)
	c1.SetTNTExplodes(true)
	c2.SetTNTExplodes(false)
	c1.SetSnowAccumulationHeight(4)
	c2.SetSnowAccumulationHeight(0)
	c1.SetWaterSourceConversion(true)
	c2.SetWaterSourceConversion(false)
	c1.SetMaxCommandChainLength(12)
	c2.SetMaxCommandChainLength(0)

	// Place distinct blocks at identical coordinates on c1 and c2 for structures & block entities.
	cmdState := MakeCommandBlockState("minecraft:command_block", "east", false)
	structSaveState := MakeStructureBlockState(StructureModeSave)
	structLoadState := MakeStructureBlockState(StructureModeLoad)
	jigsawState := MakeJigsawBlockState("north_up")
	mustState := func(name string) uint16 {
		st, ok := BlockStateByName(name, nil)
		if !ok {
			t.Fatalf("BlockStateByName(%q) not found", name)
		}
		return st
	}
	stoneState := mustState("minecraft:stone")
	goldState := mustState("minecraft:gold_block")
	diamondState := mustState("minecraft:diamond_block")
	trappedChestState := mustState("minecraft:trapped_chest")

	for _, pair := range []struct {
		c         *Cache
		fillState uint16
		cmdText   string
		author    string
		jigName   string
		sculkFreq int
	}{
		{c1, goldState, "say alpha", "alice", "minecraft:j1", 5},
		{c2, diamondState, "say beta", "bob", "minecraft:j2", 11},
	} {
		c := pair.c
		c.SetBlock(4, 64, 4, cmdState)
		c.SetCommandBlockEntityAt(4, 64, 4, CommandBlockEntityData{
			Command:     pair.cmdText,
			TrackOutput: true,
		})

		c.SetBlock(10, 64, 10, structSaveState)
		c.SetBlock(11, 64, 10, pair.fillState)
		c.SetStructureBlockDataAt(10, 64, 10, StructureBlockEntityData{
			Name:   "minecraft:shared_tpl",
			Author: pair.author,
			Mode:   StructureModeSave,
			PosX:   1, PosY: 0, PosZ: 0,
			SizeX: 1, SizeY: 1, SizeZ: 1,
		})
		if !c.SaveStructureAt(10, 64, 10) {
			t.Fatalf("SaveStructureAt failed for author=%s", pair.author)
		}

		c.SetBlock(12, 64, 10, structLoadState)
		c.SetBlock(13, 64, 10, stoneState)
		c.SetStructureBlockDataAt(12, 64, 10, StructureBlockEntityData{
			Name: "minecraft:shared_tpl",
			Mode: StructureModeLoad,
			PosX: 1, PosY: 0, PosZ: 0,
			Integrity: 1.0,
		})

		c.SetBlock(6, 64, 6, jigsawState)
		c.SetJigsawBlockEntityAt(6, 64, 6, JigsawBlockEntityData{Name: pair.jigName})

		c.SetBlock(8, 64, 8, trappedChestState)
		c.SetTrappedChestOpenCount(8, 64, 8, pair.sculkFreq)
		c.SetCopperChestOpenCount(9, 64, 9, pair.sculkFreq)

		c.SetWorldSculkSensorState(WorldSculkSensorState{
			X: 2, Y: 64, Z: 2,
			LastVibrationFrequency: pair.sculkFreq,
		})
		c.RegisterPortalPOI(BlockPos{X: 1, Y: 64, Z: 1}, PortalAxisX)
	}

	// Track a moving piston on c1 so Close() must decrement globalActiveMovingPistons.
	pistonBaseCount := globalActiveMovingPistons.Load()
	c1.SetPistonMovingBlockEntity(PistonMovingBlockEntity{
		X: 15, Y: 64, Z: 15,
		MovedState: stoneState,
		Facing:     "east",
		Extending:  true,
	})
	if got := globalActiveMovingPistons.Load(); got != pistonBaseCount+1 {
		t.Fatalf("globalActiveMovingPistons after Put on c1 = %d, want %d", got, pistonBaseCount+1)
	}

	// Hammer both caches concurrently from multiple goroutines to exercise -race.
	var wg sync.WaitGroup
	runWorker := func(c *Cache, isFirst bool) {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			c.notifyBellRung(0, 64, 0, "north")
			c.notifyNoteBlockPlayed(0, 64, 0, i%25, NoteInstrumentHarp)
			c.notifyPistonBlockEvent(BlockPos{X: 0, Y: 64, Z: 0}, false, 0, "east")
			_, _ = c.TriggerCommandBlockAt(4, 64, 4)

			if ok, _ := c.PlaceStructureAt(12, 64, 10); !ok {
				t.Errorf("PlaceStructureAt failed on isFirst=%v", isFirst)
			}
			wantFill := diamondState
			if isFirst {
				wantFill = goldState
			}
			if got := c.GetBlock(13, 64, 10); got != wantFill {
				t.Errorf("isFirst=%v placed block=%d, want %d (cross-world structure leak!)", isFirst, got, wantFill)
			}

			tod, rain, thunder := c.currentDaylightContext()
			if isFirst && (tod != 6000 || rain || thunder) {
				t.Errorf("c1 daylight leaked: %d %v %v", tod, rain, thunder)
			}
			if !isFirst && (tod != 18000 || !rain || !thunder) {
				t.Errorf("c2 daylight leaked: %d %v %v", tod, rain, thunder)
			}
			if got := c.hasEntityOnTripwire(0, 64, 0); got != isFirst {
				t.Errorf("isFirst=%v tripwire check = %v, want %v", isFirst, got, isFirst)
			}
			if got := c.DoFireTick(); got != isFirst {
				t.Errorf("isFirst=%v DoFireTick = %v, want %v", isFirst, got, isFirst)
			}
			if got := c.TNTExplodes(); got != isFirst {
				t.Errorf("isFirst=%v TNTExplodes = %v, want %v", isFirst, got, isFirst)
			}
			if got := c.WaterSourceConversion(); got != isFirst {
				t.Errorf("isFirst=%v WaterSourceConversion = %v, want %v", isFirst, got, isFirst)
			}
			wantSnow := 0
			if isFirst {
				wantSnow = 4
			}
			if got := c.SnowAccumulationHeight(); got != wantSnow {
				t.Errorf("isFirst=%v SnowAccumulationHeight = %d, want %d", isFirst, got, wantSnow)
			}
			wantMaxChain := 0
			if isFirst {
				wantMaxChain = 12
			}
			if got := c.maxCommandChainLength(); got != wantMaxChain {
				t.Errorf("isFirst=%v maxCommandChainLength = %d, want %d", isFirst, got, wantMaxChain)
			}
			if got := c.TrappedChestOpenCountAt(8, 64, 8); (isFirst && got != 5) || (!isFirst && got != 11) {
				t.Errorf("isFirst=%v TrappedChestOpenCountAt = %d", isFirst, got)
			}
			if st, ok := c.GetWorldSculkSensorState(2, 64, 2); !ok || (isFirst && st.LastVibrationFrequency != 5) || (!isFirst && st.LastVibrationFrequency != 11) {
				t.Errorf("isFirst=%v sculk sensor = %+v ok=%v", isFirst, st, ok)
			}
			if jig, ok := c.JigsawBlockEntityAt(6, 64, 6); !ok || (isFirst && jig.Name != "minecraft:j1") || (!isFirst && jig.Name != "minecraft:j2") {
				t.Errorf("isFirst=%v jigsaw = %+v ok=%v", isFirst, jig, ok)
			}
		}
	}

	wg.Add(4)
	go runWorker(c1, true)
	go runWorker(c1, true)
	go runWorker(c2, false)
	go runWorker(c2, false)
	wg.Wait()

	if bell1.Load() != 40 || bell2.Load() != 40 {
		t.Fatalf("bell counts = (%d, %d), want (40, 40)", bell1.Load(), bell2.Load())
	}
	if note1.Load() != 40 || note2.Load() != 40 {
		t.Fatalf("note counts = (%d, %d), want (40, 40)", note1.Load(), note2.Load())
	}
	if pistonEv1.Load() != 40 || pistonEv2.Load() != 40 {
		t.Fatalf("piston event counts = (%d, %d), want (40, 40)", pistonEv1.Load(), pistonEv2.Load())
	}
	if cmd1.Load() != 40 || cmd2.Load() != 40 {
		t.Fatalf("command exec counts = (%d, %d), want (40, 40)", cmd1.Load(), cmd2.Load())
	}

	// Verify per-cache SavedStructureByName isolation & package-level compat lookup.
	tpl1, ok1 := c1.SavedStructureByName("shared_tpl")
	tpl2, ok2 := c2.SavedStructureByName("shared_tpl")
	if !ok1 || !ok2 || tpl1.Author != "alice" || tpl2.Author != "bob" {
		t.Fatalf("per-cache SavedStructureByName mismatch: tpl1=(%q,%v) tpl2=(%q,%v)", tpl1.Author, ok1, tpl2.Author, ok2)
	}
	if _, ok := SavedStructureByName("shared_tpl"); !ok {
		t.Fatalf("package-level SavedStructureByName should find active template")
	}

	// Closing c1 must purge c1's state + globalActiveMovingPistons + c1's compat entry,
	// while leaving c2 completely unaffected.
	c1.Close()

	if got := globalActiveMovingPistons.Load(); got != pistonBaseCount {
		t.Fatalf("globalActiveMovingPistons after c1.Close = %d, want %d", got, pistonBaseCount)
	}
	if _, ok := c1.SavedStructureByName("shared_tpl"); ok {
		t.Fatalf("c1.SavedStructureByName still present after c1.Close")
	}
	// c2's template must still be visible via both c2 and package-level compat lookup.
	if tpl, ok := c2.SavedStructureByName("shared_tpl"); !ok || tpl.Author != "bob" {
		t.Fatalf("c2.SavedStructureByName damaged by c1.Close: (%+v, %v)", tpl, ok)
	}
	if tpl, ok := SavedStructureByName("shared_tpl"); !ok || tpl.Author != "bob" {
		t.Fatalf("package-level SavedStructureByName after c1.Close = (%+v, %v), want bob", tpl, ok)
	}
	// c1's daylight/tripwire/gamerule state should revert to defaults while c2 retains custom values.
	if tod, rain, thunder := c1.currentDaylightContext(); tod != 6000 || rain || thunder {
		t.Fatalf("c1 daylight after Close = (%d, %v, %v), want default (6000, false, false)", tod, rain, thunder)
	}
	if tod, rain, thunder := c2.currentDaylightContext(); tod != 18000 || !rain || !thunder {
		t.Fatalf("c2 daylight after c1.Close = (%d, %v, %v), want (18000, true, true)", tod, rain, thunder)
	}

	// Closing c2 must purge remaining state including savedStructureCompat.
	c2.Close()

	if _, ok := SavedStructureByName("shared_tpl"); ok {
		t.Fatalf("SavedStructureByName leaked after both caches closed")
	}
	savedStructureCompatMu.RLock()
	compatLen := len(savedStructureCompat)
	savedStructureCompatMu.RUnlock()
	if compatLen != 0 {
		t.Fatalf("savedStructureCompat len = %d after closing both caches, want 0", compatLen)
	}
}

// TestSavedStructureCompatBoundedAndPurged verifies that the backwards-compatible
// package-level saved structure cache stays bounded at maxSavedStructureCompatEntries
// and releases all references when the owning Cache closes.
func TestSavedStructureCompatBoundedAndPurged(t *testing.T) {
	c := NewCache(-1, GenerateFlat)
	defer c.Close()

	structSaveState := MakeStructureBlockState(StructureModeSave)
	c.SetBlock(0, 64, 0, structSaveState)
	stoneState, ok := BlockStateByName("minecraft:stone", nil)
	if !ok {
		t.Fatalf("BlockStateByName(minecraft:stone) not found")
	}
	c.SetBlock(1, 64, 0, stoneState)

	const total = maxSavedStructureCompatEntries + 40
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("minecraft:bound_tpl_%d", i)
		c.SetStructureBlockDataAt(0, 64, 0, StructureBlockEntityData{
			Name: name,
			Mode: StructureModeSave,
			PosX: 1, PosY: 0, PosZ: 0,
			SizeX: 1, SizeY: 1, SizeZ: 1,
		})
		if !c.SaveStructureAt(0, 64, 0) {
			t.Fatalf("SaveStructureAt(%s) failed", name)
		}
	}

	savedStructureCompatMu.RLock()
	compatLen := len(savedStructureCompat)
	savedStructureCompatMu.RUnlock()
	if compatLen > maxSavedStructureCompatEntries {
		t.Fatalf("savedStructureCompat len = %d, exceeds bound %d", compatLen, maxSavedStructureCompatEntries)
	}
	// Per-cache lookup still has all templates saved on c.
	if _, ok := c.SavedStructureByName("minecraft:bound_tpl_0"); !ok {
		t.Fatalf("per-cache SavedStructureByName missing earliest template")
	}
	// Package-level lookup has the most recent template.
	if _, ok := SavedStructureByName(fmt.Sprintf("minecraft:bound_tpl_%d", total-1)); !ok {
		t.Fatalf("package-level SavedStructureByName missing latest template")
	}

	c.Close()

	savedStructureCompatMu.RLock()
	remaining := 0
	for _, e := range savedStructureCompat {
		if e.owner == c {
			remaining++
		}
	}
	savedStructureCompatMu.RUnlock()
	if remaining != 0 {
		t.Fatalf("savedStructureCompat retained %d entries owned by closed cache", remaining)
	}
}

// TestZeroValueCacheSubsystemsSafe verifies a zero-value &Cache{} (constructed
// without NewCache) works cleanly with cacheSubsystems and Close().
func TestZeroValueCacheSubsystemsSafe(t *testing.T) {
	var c Cache
	c.SetBellRingListener(func(x, y, z int, dir string) {})
	c.SetDoFireTick(false)
	c.SetTNTExplodes(false)
	c.SetSnowAccumulationHeight(3)
	c.SetDaylightContextProvider(func() (int64, bool, bool) { return 12000, false, false })
	c.SetTripwireEntityCheck(func(x, y, z int) bool { return true })
	c.SetMaxCommandChainLength(8)

	if c.DoFireTick() {
		t.Fatalf("zero-value Cache DoFireTick = true, want false")
	}
	if tod, _, _ := c.currentDaylightContext(); tod != 12000 {
		t.Fatalf("zero-value Cache daylight tod = %d, want 12000", tod)
	}
	if !c.hasEntityOnTripwire(0, 0, 0) {
		t.Fatalf("zero-value Cache tripwire = false, want true")
	}
	c.Close()
	if tod, _, _ := c.currentDaylightContext(); tod != 6000 {
		t.Fatalf("zero-value Cache daylight after Close = %d, want 6000", tod)
	}
}
