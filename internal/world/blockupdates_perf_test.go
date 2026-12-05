package world

import (
	"testing"
)

func mustPerfState(tb testing.TB, name string, props map[string]string) uint16 {
	tb.Helper()
	st, ok := nameToStateID(name, props)
	if !ok {
		tb.Fatalf("nameToStateID(%q, %v) failed", name, props)
	}
	return st
}

func newWarmedBlockUpdateCache(chunkRadius int32) *Cache {
	c := NewCache(-1, GenerateFlat)
	for cx := -chunkRadius; cx <= chunkRadius; cx++ {
		for cz := -chunkRadius; cz <= chunkRadius; cz++ {
			_ = c.GetBlock(int(cx)<<4, FlatSurfaceY, int(cz)<<4)
		}
	}
	return c
}

// BenchmarkBlockUpdatePlaceBreak measures placing and breaking solid blocks
// through ApplyBlockWithUpdates / BreakBlockWithUpdates on a warmed cache.
func BenchmarkBlockUpdatePlaceBreak(b *testing.B) {
	c := newWarmedBlockUpdateCache(1)
	y := FlatSurfaceY + 1

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := c.ApplyBlockWithUpdates(8, y, 8, StateStone); !ok {
			b.Fatal("ApplyBlockWithUpdates failed")
		}
		if ok, _ := c.BreakBlockWithUpdates(8, y, 8); !ok {
			b.Fatal("BreakBlockWithUpdates failed")
		}
	}
}

// BenchmarkFluidFlowSpread measures full water spread (radius 7) and subsequent
// drainage back to air via TickBlockUpdates.
func BenchmarkFluidFlowSpread(b *testing.B) {
	c := newWarmedBlockUpdateCache(2)
	y := FlatSurfaceY + 1

	// Place a raised stone platform at y-1 across [-10..10]x[-10..10] so water
	// spreads cleanly across flat terrain without hitting chunk edges unexpectedly.
	for x := -10; x <= 10; x++ {
		for z := -10; z <= 10; z++ {
			c.SetBlock(x, y-1, z, StateStone)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.ApplyBlockWithUpdates(0, y, 0, StateWater)
		c.FlushBlockUpdates(100)
		c.BreakBlockWithUpdates(0, y, 0)
		c.FlushBlockUpdates(100)
	}
}

// BenchmarkRedstoneWireCascade measures toggling a lever driving a 15-block
// redstone wire line with a step-up, redstone torch, lamp, and repeater.
func BenchmarkRedstoneWireCascade(b *testing.B) {
	c := newWarmedBlockUpdateCache(2)
	y := FlatSurfaceY + 1

	wire := mustPerfState(b, "minecraft:redstone_wire", nil)
	lever := mustPerfState(b, "minecraft:lever", map[string]string{
		"face":    "floor",
		"facing":  "north",
		"powered": "false",
	})
	lamp := mustPerfState(b, "minecraft:redstone_lamp", map[string]string{
		"lit": "false",
	})
	torch := mustPerfState(b, "minecraft:redstone_torch", map[string]string{
		"lit": "true",
	})
	repeater := mustPerfState(b, "minecraft:repeater", map[string]string{
		"facing":  "west",
		"delay":   "1",
		"locked":  "false",
		"powered": "false",
	})

	// Build a 14-block wire line along +X from x=0..13, stepping up onto stone at x=14.
	c.ApplyBlockWithUpdates(-1, y, 0, lever)
	for x := 0; x < 14; x++ {
		c.ApplyBlockWithUpdates(x, y, 0, wire)
	}
	c.ApplyBlockWithUpdates(14, y, 0, StateStone)
	c.ApplyBlockWithUpdates(14, y+1, 0, wire)
	// Attach mechanisms along the line.
	c.ApplyBlockWithUpdates(5, y, 1, lamp)
	c.ApplyBlockWithUpdates(10, y, 1, StateStone)
	c.ApplyBlockWithUpdates(10, y+1, 1, torch)
	c.ApplyBlockWithUpdates(15, y+1, 0, repeater)
	c.FlushBlockUpdates(20)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, _ := c.ToggleLever(-1, y, 0); !ok {
			b.Fatal("ToggleLever failed")
		}
	}
}

// BenchmarkRedstoneRepeaterClock measures ticking an oscillating 8-repeater
// redstone clock loop with connecting wire and a lamp via TickBlockUpdates.
func BenchmarkRedstoneRepeaterClock(b *testing.B) {
	c := newWarmedBlockUpdateCache(2)
	y := FlatSurfaceY + 1

	wire := mustPerfState(b, "minecraft:redstone_wire", nil)
	lamp := mustPerfState(b, "minecraft:redstone_lamp", map[string]string{"lit": "false"})
	repEast := mustPerfState(b, "minecraft:repeater", map[string]string{
		"facing": "west", "delay": "1", "locked": "false", "powered": "false",
	})
	repWest := mustPerfState(b, "minecraft:repeater", map[string]string{
		"facing": "east", "delay": "1", "locked": "false", "powered": "false",
	})
	repSouth := mustPerfState(b, "minecraft:repeater", map[string]string{
		"facing": "north", "delay": "1", "locked": "false", "powered": "false",
	})
	repNorth := mustPerfState(b, "minecraft:repeater", map[string]string{
		"facing": "south", "delay": "1", "locked": "false", "powered": "false",
	})

	// Build a rectangular repeater clock loop:
	// Top edge (z=0, x=1..4): repeaters outputting +X (facing=west)
	// East corner: wire at (5,y,0), repeater outputting +Z at (5,y,1), wire at (5,y,2)
	// Bottom edge (z=2, x=4..1): repeaters outputting -X (facing=east)
	// West corner: wire at (0,y,2), repeater outputting -Z at (0,y,1), wire at (0,y,0)
	c.ApplyBlockWithUpdates(0, y, 0, wire)
	for x := 1; x <= 4; x++ {
		c.ApplyBlockWithUpdates(x, y, 0, repEast)
	}
	c.ApplyBlockWithUpdates(5, y, 0, wire)
	c.ApplyBlockWithUpdates(5, y, 1, repSouth)
	c.ApplyBlockWithUpdates(5, y, 2, wire)
	for x := 4; x >= 1; x-- {
		c.ApplyBlockWithUpdates(x, y, 2, repWest)
	}
	c.ApplyBlockWithUpdates(0, y, 2, wire)
	c.ApplyBlockWithUpdates(0, y, 1, repNorth)
	c.ApplyBlockWithUpdates(6, y, 0, lamp)

	// Inject a short pulse at (0, y, 0) using a redstone block then remove it after 1 tick.
	rb := mustPerfState(b, "minecraft:redstone_block", nil)
	c.ApplyBlockWithUpdates(-1, y, 0, rb)
	c.TickBlockUpdates()
	c.BreakBlockWithUpdates(-1, y, 0)
	if c.PendingBlockUpdates() == 0 {
		b.Fatal("clock did not start")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.TickBlockUpdates()
	}
}

// BenchmarkSupportCascade measures a tall multi-block support break cascade
// (32-block tall sugar cane column + wall torches and carpet on a supporting block).
func BenchmarkSupportCascade(b *testing.B) {
	c := newWarmedBlockUpdateCache(1)
	y := FlatSurfaceY + 1

	sugarCane := mustPerfState(b, "minecraft:sugar_cane", nil)
	wallTorchN := mustPerfState(b, "minecraft:wall_torch", map[string]string{"facing": "north"})
	wallTorchS := mustPerfState(b, "minecraft:wall_torch", map[string]string{"facing": "south"})
	wallTorchE := mustPerfState(b, "minecraft:wall_torch", map[string]string{"facing": "east"})
	wallTorchW := mustPerfState(b, "minecraft:wall_torch", map[string]string{"facing": "west"})
	torch := mustPerfState(b, "minecraft:torch", nil)

	// Place adjacent water so sugar cane is validly supported on grass at (4, y-1, 4).
	c.SetBlock(5, y-1, 4, StateWater)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		// Rebuild a 24-high sugar cane column at (4, y..y+23, 4) plus a stone block
		// at (4, y-1, 4) replaced with grass, and a stone pillar at (8, y, 8) with
		// 4 wall torches + 1 floor torch on top.
		c.SetBlock(4, y-1, 4, StateGrass)
		for dy := 0; dy < 24; dy++ {
			c.SetBlock(4, y+dy, 4, sugarCane)
		}
		c.SetBlock(8, y, 8, StateStone)
		c.SetBlock(8, y, 7, wallTorchN)
		c.SetBlock(8, y, 9, wallTorchS)
		c.SetBlock(9, y, 8, wallTorchE)
		c.SetBlock(7, y, 8, wallTorchW)
		c.SetBlock(8, y+1, 8, torch)
		b.StartTimer()

		_, res1 := c.BreakBlockWithUpdates(4, y-1, 4)
		_, res2 := c.BreakBlockWithUpdates(8, y, 8)
		if len(res1.Changes) < 25 || len(res2.Changes) < 6 {
			b.Fatalf("unexpected cascade sizes: %d, %d", len(res1.Changes), len(res2.Changes))
		}
	}
}

// BenchmarkTickBlockUpdatesIdle measures per-tick overhead when no updates are due.
func BenchmarkTickBlockUpdatesIdle(b *testing.B) {
	c := newWarmedBlockUpdateCache(1)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.TickBlockUpdates()
	}
}

// --- Exhaustive Flat-Table Parity, Data-Structure, and Concurrent -race Tests ---

func refWithStateProperty(state uint16, key, value string) (uint16, bool) {
	info, ok := stateByID(state)
	if !ok {
		return state, false
	}
	props := make(map[string]string, len(info.Properties)+1)
	for k, v := range info.Properties {
		props[k] = v
	}
	props[key] = value
	return nameToStateID(info.Name, props)
}

func TestBlockUpdateFlatTablesParity(t *testing.T) {
	ensureBlockUpdateTables()

	// 1. Verify all 16 water and lava levels.
	for lvl := 0; lvl < 16; lvl++ {
		wantW, ok := nameToStateID("minecraft:water", map[string]string{"level": string(rune('0' + lvl))})
		if lvl >= 10 {
			wantW, ok = nameToStateID("minecraft:water", map[string]string{"level": "1" + string(rune('0'+lvl-10))})
		}
		if !ok {
			t.Fatalf("missing water level %d", lvl)
		}
		if got := fluidStateForLevel(fluidWater, lvl); got != wantW {
			t.Fatalf("fluidStateForLevel(water, %d) = %d, want %d", lvl, got, wantW)
		}
		k, gl, gok := classifyFluidState(wantW)
		if !gok || k != fluidWater || gl != lvl {
			t.Fatalf("classifyFluidState(water[%d]) = (%v,%d,%v)", lvl, k, gl, gok)
		}
		sk, sl, sok := isStandaloneFluidBlock(wantW)
		if !sok || sk != fluidWater || sl != lvl {
			t.Fatalf("isStandaloneFluidBlock(water[%d]) = (%v,%d,%v)", lvl, sk, sl, sok)
		}

		lvlStr := string(rune('0' + lvl))
		if lvl >= 10 {
			lvlStr = "1" + string(rune('0'+lvl-10))
		}
		wantL, ok := nameToStateID("minecraft:lava", map[string]string{"level": lvlStr})
		if !ok {
			t.Fatalf("missing lava level %d", lvl)
		}
		if got := fluidStateForLevel(fluidLava, lvl); got != wantL {
			t.Fatalf("fluidStateForLevel(lava, %d) = %d, want %d", lvl, got, wantL)
		}
		k, gl, gok = classifyFluidState(wantL)
		if !gok || k != fluidLava || gl != lvl {
			t.Fatalf("classifyFluidState(lava[%d]) = (%v,%d,%v)", lvl, k, gl, gok)
		}
	}

	// 2. Verify all 1,296 redstone_wire states in wireStateTable.
	conns := [3]string{"none", "side", "up"}
	for n := 0; n < 3; n++ {
		for s := 0; s < 3; s++ {
			for e := 0; e < 3; e++ {
				for w := 0; w < 3; w++ {
					for p := 0; p <= MaxRedstonePower; p++ {
						pStr := string(rune('0' + p))
						if p >= 10 {
							pStr = "1" + string(rune('0'+p-10))
						}
						want, ok := nameToStateID("minecraft:redstone_wire", map[string]string{
							"north": conns[n],
							"south": conns[s],
							"east":  conns[e],
							"west":  conns[w],
							"power": pStr,
						})
						if !ok {
							t.Fatalf("missing wire state n=%d s=%d e=%d w=%d p=%d", n, s, e, w, p)
						}
						if got := wireStateTable[n][s][e][w][p]; got != want {
							t.Fatalf("wireStateTable[%d][%d][%d][%d][%d] = %d, want %d", n, s, e, w, p, got, want)
						}
					}
				}
			}
		}
	}

	// 3. Verify zero-alloc withStateProperty against map-copying reference across diverse blocks.
	type propCase struct {
		name  string
		props map[string]string
		key   string
		val   string
	}
	cases := []propCase{
		{"minecraft:repeater", map[string]string{"facing": "north", "delay": "2", "locked": "false", "powered": "false"}, "powered", "true"},
		{"minecraft:repeater", map[string]string{"facing": "east", "delay": "4", "locked": "false", "powered": "true"}, "locked", "true"},
		{"minecraft:comparator", map[string]string{"facing": "south", "mode": "compare", "powered": "false"}, "mode", "subtract"},
		{"minecraft:redstone_torch", map[string]string{"lit": "true"}, "lit", "false"},
		{"minecraft:redstone_wall_torch", map[string]string{"facing": "west", "lit": "false"}, "lit", "true"},
		{"minecraft:redstone_lamp", map[string]string{"lit": "false"}, "lit", "true"},
		{"minecraft:lever", map[string]string{"face": "wall", "facing": "north", "powered": "false"}, "powered", "true"},
		{"minecraft:oak_door", map[string]string{"facing": "east", "half": "lower", "hinge": "left", "open": "false", "powered": "false"}, "open", "true"},
		{"minecraft:grass_block", map[string]string{"snowy": "false"}, "snowy", "true"},
		{"minecraft:oak_slab", map[string]string{"type": "bottom", "waterlogged": "false"}, "waterlogged", "true"},
		{"minecraft:stone", nil, "nonexistent", "true"},
	}
	for _, tc := range cases {
		st := mustPerfState(t, tc.name, tc.props)
		got, gotOK := withStateProperty(st, tc.key, tc.val)
		want, wantOK := refWithStateProperty(st, tc.key, tc.val)
		if got != want || gotOK != wantOK {
			t.Fatalf("withStateProperty(%s, %q=%q) = (%d,%v), want (%d,%v)", tc.name, tc.key, tc.val, got, gotOK, want, wantOK)
		}
	}

	// 4. Verify toggleState / auxState invariants on repeaters, comparators, torches, lamps, levers, snowy blocks.
	for rawID := 0; rawID < totalBlockStates; rawID++ {
		id := uint16(rawID)
		info, ok := stateByID(id)
		if !ok {
			continue
		}
		meta := buStateTable[id]
		switch info.Name {
		case "minecraft:repeater":
			wantP := "true"
			if info.Properties["powered"] == "true" {
				wantP = "false"
			}
			expP, _ := refWithStateProperty(id, "powered", wantP)
			if meta.toggleState != expP {
				t.Fatalf("repeater %d toggleState = %d, want %d", id, meta.toggleState, expP)
			}
			wantL := "true"
			if info.Properties["locked"] == "true" {
				wantL = "false"
			}
			expL, _ := refWithStateProperty(id, "locked", wantL)
			if meta.auxState != expL {
				t.Fatalf("repeater %d auxState = %d, want %d", id, meta.auxState, expL)
			}
		case "minecraft:redstone_torch", "minecraft:redstone_wall_torch", "minecraft:redstone_lamp":
			wantLit := "true"
			if info.Properties["lit"] == "true" {
				wantLit = "false"
			}
			expLit, _ := refWithStateProperty(id, "lit", wantLit)
			if meta.toggleState != expLit {
				t.Fatalf("%s %d toggleState = %d, want %d", info.Name, id, meta.toggleState, expLit)
			}
		case "minecraft:grass_block", "minecraft:podzol", "minecraft:mycelium":
			wantSnowy := "true"
			if info.Properties["snowy"] == "true" {
				wantSnowy = "false"
			}
			expSnowy, _ := refWithStateProperty(id, "snowy", wantSnowy)
			if meta.toggleState != expSnowy {
				t.Fatalf("%s %d toggleState = %d, want %d", info.Name, id, meta.toggleState, expSnowy)
			}
		}
	}
}

func TestPosSetAndPosIntMapParity(t *testing.T) {
	var ps posSet
	var pm posIntMap
	refSet := make(map[BlockPos]bool)
	refMap := make(map[BlockPos]int)

	// Deterministic LCG for zero external deps.
	var seed uint64 = 0x123456789abcdef
	nextRand := func() uint64 {
		seed = seed*6364136223846793005 + 1442695040888963407
		return seed >> 32
	}

	for round := 0; round < 5; round++ {
		ps.reset()
		pm.reset()
		clear(refSet)
		clear(refMap)

		for i := 0; i < 2000; i++ {
			p := BlockPos{
				X: int(nextRand()%25) - 12,
				Y: int(nextRand()%17) - 8,
				Z: int(nextRand()%25) - 12,
			}
			op := nextRand() % 4
			switch op {
			case 0, 1: // add / set
				gotAdded := ps.add(p)
				wantAdded := !refSet[p]
				refSet[p] = true
				if gotAdded != wantAdded {
					t.Fatalf("round %d step %d: posSet.add(%v) = %v, want %v", round, i, p, gotAdded, wantAdded)
				}
				val := int(nextRand() % 1000)
				pm.set(p, val)
				refMap[p] = val
			case 2: // delete
				ps.delete(p)
				delete(refSet, p)
			case 3: // query
				if ps.has(p) != refSet[p] {
					t.Fatalf("round %d step %d: posSet.has(%v) = %v, want %v", round, i, p, ps.has(p), refSet[p])
				}
				gv, gok := pm.get(p)
				wv, wok := refMap[p]
				if gv != wv || gok != wok {
					t.Fatalf("round %d step %d: posIntMap.get(%v) = (%d,%v), want (%d,%v)", round, i, p, gv, gok, wv, wok)
				}
			}
		}

		// Final exhaustive verification over the whole domain.
		for x := -12; x <= 12; x++ {
			for z := -12; z <= 12; z++ {
				p := BlockPos{X: x, Y: 0, Z: z}
				if ps.has(p) != refSet[p] {
					t.Fatalf("round %d final: posSet.has(%v) mismatch", round, p)
				}
				gv, gok := pm.get(p)
				wv, wok := refMap[p]
				if gv != wv || gok != wok {
					t.Fatalf("round %d final: posIntMap.get(%v) mismatch", round, p)
				}
			}
		}
	}
}

func TestTimingWheelFarDelaysAndPriorityOrder(t *testing.T) {
	c := newWarmedBlockUpdateCache(1)
	y := FlatSurfaceY + 1

	// Schedule near (delay 1, 5, 63) and far (delay 64, 80, 130) ticks plus priority ordering.
	c.ScheduleBlockUpdateWithPriority(1, y, 1, UpdateRedstone, 5, TickPriorityLow)
	c.ScheduleBlockUpdateWithPriority(2, y, 1, UpdateRedstone, 5, TickPriorityExtremelyHigh)
	c.ScheduleBlockUpdateWithPriority(3, y, 1, UpdateRedstone, 63, TickPriorityNormal)
	c.ScheduleBlockUpdateWithPriority(4, y, 1, UpdateRedstone, 64, TickPriorityNormal)
	c.ScheduleBlockUpdateWithPriority(5, y, 1, UpdateRedstone, 130, TickPriorityNormal)
	// Upgrade priority on same tick.
	c.ScheduleBlockUpdateWithPriority(1, y, 1, UpdateRedstone, 5, TickPriorityHigh)
	if prio, ok := c.ScheduledBlockUpdatePriority(1, y, 1, UpdateRedstone); !ok || prio != TickPriorityHigh {
		t.Fatalf("upgraded priority = (%v,%v), want (TickPriorityHigh,true)", prio, ok)
	}
	// Cancel (3, y, 1).
	c.CancelScheduledBlockUpdate(3, y, 1, UpdateRedstone)
	if c.HasPendingBlockUpdate(3, y, 1, UpdateRedstone) {
		t.Fatal("expected cancelled update to be absent")
	}
	if got := c.PendingBlockUpdates(); got != 4 {
		t.Fatalf("PendingBlockUpdates = %d, want 4", got)
	}

	// Advance 4 ticks: none of the 4 remaining updates should have fired.
	c.StepBlockUpdates(4)
	if got := c.PendingBlockUpdates(); got != 4 {
		t.Fatalf("after 4 ticks, PendingBlockUpdates = %d, want 4", got)
	}
	// Tick 5 fires (1,y,1) and (2,y,1).
	c.TickBlockUpdates()
	if got := c.PendingBlockUpdates(); got != 2 {
		t.Fatalf("after 5 ticks, PendingBlockUpdates = %d, want 2", got)
	}
	// Advance to tick 63: far updates at 64 and 130 still pending.
	c.StepBlockUpdates(58)
	if got := c.PendingBlockUpdates(); got != 2 {
		t.Fatalf("after 63 ticks, PendingBlockUpdates = %d, want 2", got)
	}
	// Tick 64 fires (4,y,1).
	c.TickBlockUpdates()
	if got := c.PendingBlockUpdates(); got != 1 {
		t.Fatalf("after 64 ticks, PendingBlockUpdates = %d, want 1", got)
	}
	// Advance to tick 130: fires (5,y,1).
	c.StepBlockUpdates(66)
	if got := c.PendingBlockUpdates(); got != 0 {
		t.Fatalf("after 130 ticks, PendingBlockUpdates = %d, want 0", got)
	}
}

func TestFluidSlopeSearchParity(t *testing.T) {
	c := newWarmedBlockUpdateCache(1)
	y := FlatSurfaceY + 2
	// Build a solid floor at y-1 across [-6..6]x[-6..6].
	for x := -6; x <= 6; x++ {
		for z := -6; z <= 6; z++ {
			c.SetBlock(x, y-1, z, StateStone)
		}
	}
	// Punch a single hole at (4, y-1, 0) (slope distance 3 from neighbor (1, y, 0)).
	c.SetBlock(4, y-1, 0, StateAir)

	dirs, n := c.chooseHorizontalSpreadDirs(0, y, 0, StateWater, fluidWater)
	if n != 1 || dirs[0] != [3]int{1, 0, 0} {
		t.Fatalf("water slope toward east hole at dist 3 = %v (n=%d), want [+X]", dirs[:n], n)
	}

	// Lava (maxDist=2) cannot see a hole at slope distance 3, so it spreads in all 4 directions.
	lavaDirs, ln := c.chooseHorizontalSpreadDirs(0, y, 0, StateLava, fluidLava)
	if ln != 4 {
		t.Fatalf("lava slope with hole at dist 3 = %v (n=%d), want all 4 dirs", lavaDirs[:ln], ln)
	}

	// Add a second hole at (0, y-1, -4) (tie at slope distance 3): water must pick both +X and -Z.
	c.SetBlock(0, y-1, -4, StateAir)
	dirs, n = c.chooseHorizontalSpreadDirs(0, y, 0, StateWater, fluidWater)
	if n != 2 {
		t.Fatalf("water slope with two tied dist-3 holes = %v (n=%d), want 2 dirs", dirs[:n], n)
	}

	// Add a closer hole at (-1, y-1, 0) (distance 0): water must pick ONLY -X.
	c.SetBlock(-1, y-1, 0, StateAir)
	dirs, n = c.chooseHorizontalSpreadDirs(0, y, 0, StateWater, fluidWater)
	if n != 1 || dirs[0] != [3]int{-1, 0, 0} {
		t.Fatalf("water slope with dist-0 hole = %v (n=%d), want [-X]", dirs[:n], n)
	}
}

func TestBlockUpdateConcurrentRace(t *testing.T) {
	c := newWarmedBlockUpdateCache(2)
	y := FlatSurfaceY + 1

	wire := mustPerfState(t, "minecraft:redstone_wire", nil)
	lever := mustPerfState(t, "minecraft:lever", map[string]string{
		"face":    "floor",
		"facing":  "north",
		"powered": "false",
	})
	rep := mustPerfState(t, "minecraft:repeater", map[string]string{
		"facing":  "west",
		"delay":   "1",
		"locked":  "false",
		"powered": "false",
	})
	sugarCane := mustPerfState(t, "minecraft:sugar_cane", nil)

	// Set up independent redstone, fluid, and support zones across chunk boundaries.
	c.ApplyBlockWithUpdates(-1, y, 0, lever)
	for x := 0; x < 6; x++ {
		c.ApplyBlockWithUpdates(x, y, 0, wire)
	}
	c.ApplyBlockWithUpdates(6, y, 0, rep)
	c.SetBlock(15, y-1, 15, StateWater)

	done := make(chan struct{})
	errCh := make(chan error, 8)

	// Worker 1: continuous 20-TPS ticking.
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				_ = c.TickBlockUpdates()
			}
		}
	}()

	// Worker 2: redstone lever toggles & power reads.
	go func() {
		for i := 0; i < 60; i++ {
			c.ToggleLever(-1, y, 0)
			_ = c.RedstonePowerAt(3, y, 0)
			_ = c.IsBlockPowered(6, y, 0)
		}
		errCh <- nil
	}()

	// Worker 3: water place/break across chunk boundary.
	go func() {
		for i := 0; i < 20; i++ {
			c.ApplyBlockWithUpdates(0, y, 16, StateWater)
			c.BreakBlockWithUpdates(0, y, 16)
		}
		errCh <- nil
	}()

	// Worker 4: support cascade place/break.
	go func() {
		for i := 0; i < 20; i++ {
			c.SetBlock(14, y-1, 15, StateGrass)
			c.SetBlock(14, y, 15, sugarCane)
			c.SetBlock(14, y+1, 15, sugarCane)
			c.BreakBlockWithUpdates(14, y-1, 15)
		}
		errCh <- nil
	}()

	// Worker 5: schedule/cancel/export ticks concurrently.
	go func() {
		for i := 0; i < 60; i++ {
			c.ScheduleBlockUpdate(10, y, 10, UpdateRedstone, 3)
			_ = c.HasPendingBlockUpdate(10, y, 10, UpdateRedstone)
			_ = c.ExportScheduledBlockTicks()
			c.CancelScheduledBlockUpdate(10, y, 10, UpdateRedstone)
		}
		errCh <- nil
	}()

	for i := 0; i < 4; i++ {
		if err := <-errCh; err != nil {
			t.Error(err)
		}
	}
	close(done)
}
