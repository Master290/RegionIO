package world

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"

	"regionio/internal/nbt"
)

func mustPistonPerfState(tb testing.TB, name string, props map[string]string) uint16 {
	tb.Helper()
	st, ok := nameToStateID(name, props)
	if !ok {
		tb.Fatalf("nameToStateID(%q, %v) failed", name, props)
	}
	return st
}

func newWarmedPistonPerfCache(chunkRadius int32) *Cache {
	c := NewCache(-1, GenerateFlat)
	for cx := -chunkRadius; cx <= chunkRadius; cx++ {
		for cz := -chunkRadius; cz <= chunkRadius; cz++ {
			_ = c.GetBlock(int(cx)<<4, FlatSurfaceY, int(cz)<<4)
		}
	}
	return c
}

// BenchmarkTickMovingPistonsIdle measures the 20-TPS steady-state overhead of
// stepAllMovingPistons when no moving pistons are active.
func BenchmarkTickMovingPistonsIdle(b *testing.B) {
	b.Run("Fresh", func(b *testing.B) {
		c := newWarmedPistonPerfCache(1)
		defer c.Close()
		var res BlockUpdateResult
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res.Changes = res.Changes[:0]
			c.stepAllMovingPistons(uint64(i+1), &res)
		}
	})

	b.Run("EmptyTracker", func(b *testing.B) {
		c := newWarmedPistonPerfCache(1)
		defer c.Close()
		// Populate tracker then clear it so tracker exists with 0 active moving blocks.
		y := FlatSurfaceY + 2
		be := NewPistonMovingBlockEntity(4, y, 4, StateStone, "east", true, false)
		c.SetPistonMovingBlockEntity(be)
		c.RemovePistonMovingBlockEntityAt(4, y, 4)

		var res BlockUpdateResult
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res.Changes = res.Changes[:0]
			c.stepAllMovingPistons(uint64(i+1), &res)
		}
	})
}

// BenchmarkTickMovingPistonsActive measures stepping N active PistonMovingBlockEntities
// through their full 2-tick lifecycle (progress 0->0.5, then 0.5->1.0 + finalization).
func BenchmarkTickMovingPistonsActive(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			c := newWarmedPistonPerfCache(2)
			defer c.Close()
			y := FlatSurfaceY + 3
			mpState := MovingPistonBlockState("east", false)

			type cell struct{ x, y, z int }
			cells := make([]cell, count)
			for i := 0; i < count; i++ {
				cells[i] = cell{
					x: (i % 8) * 3,
					y: y + (i/16)*2,
					z: ((i / 8) % 2) * 3,
				}
			}

			seed := func() {
				for _, p := range cells {
					c.SetBlock(p.x, p.y, p.z, mpState)
					be := NewPistonMovingBlockEntity(p.x, p.y, p.z, StateStone, "east", true, false)
					c.setPistonMovingBlockEntityInternal(be, false)
				}
			}

			var res BlockUpdateResult
			var tick uint64 = 10
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				seed()
				b.StartTimer()

				res.Changes = res.Changes[:0]
				res.LightChanged = res.LightChanged[:0]
				res.Drops = res.Drops[:0]
				tick++
				c.stepAllMovingPistons(tick, &res)
				tick++
				c.stepAllMovingPistons(tick, &res)
			}
		})
	}
}

// BenchmarkPistonResolveSlimeChain12 measures ResolvePistonStructure on a maximal
// 12-block branched slime + honey + stone structure with adjacent non-sticking honey
// and glazed terracotta.
func BenchmarkPistonResolveSlimeChain12(b *testing.B) {
	c := newWarmedPistonPerfCache(2)
	defer c.Close()
	y := FlatSurfaceY + 3

	stickyEast := mustPistonPerfState(b, "minecraft:sticky_piston", map[string]string{
		"facing":   "east",
		"extended": "false",
	})
	slime := mustPistonPerfState(b, "minecraft:slime_block", nil)
	honey := mustPistonPerfState(b, "minecraft:honey_block", nil)
	glazed := mustPistonPerfState(b, "minecraft:white_glazed_terracotta", map[string]string{
		"facing": "north",
	})

	// 12-block branched structure:
	// slime spine (1..4, y, 10) [4] -> stone bridge (5, y, 10) [1] -> honey wing (6, y, 10..12) [3]
	// + 4 lateral stones [4] = 12 blocks total.
	// Adjacent non-sticking honey at (1, y, 9) and lateral glazed terracotta at (2, y, 11).
	c.SetBlock(0, y, 10, stickyEast)
	for x := 1; x <= 4; x++ {
		c.SetBlock(x, y, 10, slime)
	}
	c.SetBlock(5, y, 10, StateStone)
	for z := 10; z <= 12; z++ {
		c.SetBlock(6, y, z, honey)
	}
	c.SetBlock(2, y+1, 10, StateStone)
	c.SetBlock(2, y-1, 10, StateStone)
	c.SetBlock(3, y, 9, StateStone)
	c.SetBlock(6, y+1, 11, StateStone)
	c.SetBlock(1, y, 9, honey)
	c.SetBlock(2, y, 11, glazed)

	toPush, _, ok := c.ResolvePistonStructure(0, y, 10, "east", true)
	if !ok || len(toPush) != 12 {
		b.Fatalf("expected 12 pushed blocks, got ok=%v len=%d", ok, len(toPush))
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tp, td, ok := c.ResolvePistonStructure(0, y, 10, "east", true)
		if !ok || len(tp) != 12 || len(td) != 0 {
			b.Fatalf("unexpected resolve result: ok=%v push=%d destroy=%d", ok, len(tp), len(td))
		}
	}
}

// BenchmarkPistonExtendRetractCycle measures a complete sticky-piston extend +
// 2-tick completion + retract + 2-tick completion cycle moving a 6-block slime+stone cluster.
func BenchmarkPistonExtendRetractCycle(b *testing.B) {
	c := newWarmedPistonPerfCache(2)
	defer c.Close()
	y := FlatSurfaceY + 3

	stickyEast := mustPistonPerfState(b, "minecraft:sticky_piston", map[string]string{
		"facing":   "east",
		"extended": "false",
	})
	slime := mustPistonPerfState(b, "minecraft:slime_block", nil)
	lever := mustPistonPerfState(b, "minecraft:lever", map[string]string{
		"face":    "wall",
		"facing":  "north",
		"powered": "false",
	})

	c.ApplyBlockWithUpdates(10, y, 10, stickyEast)
	c.ApplyBlockWithUpdates(11, y, 10, slime)
	c.ApplyBlockWithUpdates(12, y, 10, slime)
	c.ApplyBlockWithUpdates(11, y+1, 10, StateStone)
	c.ApplyBlockWithUpdates(12, y+1, 10, StateStone)
	c.ApplyBlockWithUpdates(11, y, 11, StateStone)
	c.ApplyBlockWithUpdates(12, y, 11, StateStone)
	c.ApplyBlockWithUpdates(10, y, 9, lever)
	c.FlushBlockUpdates(10)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.ToggleLever(10, y, 9)
		c.StepBlockUpdates(PistonTickDelay)
		c.ToggleLever(10, y, 9)
		c.StepBlockUpdates(PistonTickDelay)
	}
}

// BenchmarkIsPistonPoweredQC measures direct + quasi-connectivity power checks on a piston.
func BenchmarkIsPistonPoweredQC(b *testing.B) {
	c := newWarmedPistonPerfCache(1)
	defer c.Close()
	y := FlatSurfaceY + 3

	pistonEast := mustPistonPerfState(b, "minecraft:piston", map[string]string{
		"facing":   "east",
		"extended": "false",
	})
	redstoneBlock := mustPistonPerfState(b, "minecraft:redstone_block", nil)

	// Unpowered piston at (4, y, 4); QC-powered piston at (10, y, 4) with redstone block at (10, y+2, 4).
	c.SetBlock(4, y, 4, pistonEast)
	c.SetBlock(10, y, 4, pistonEast)
	c.SetBlock(10, y+2, 4, redstoneBlock)

	if c.IsPistonPowered(4, y, 4, "east") {
		b.Fatal("expected unpowered piston at (4,y,4)")
	}
	if !c.IsPistonPowered(10, y, 4, "east") {
		b.Fatal("expected QC-powered piston at (10,y,4)")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if c.IsPistonPowered(4, y, 4, "east") {
			b.Fatal("unexpected power")
		}
		if !c.IsPistonPowered(10, y, 4, "east") {
			b.Fatal("expected QC power")
		}
	}
}

// --- Parity & Concurrent -race Tests ---

func refCanPistonPushBlockInDirection(state uint16, moveDir string, allowDestroy bool, pistonActionDir string) bool {
	if isAirState(state) {
		return true
	}
	info, ok := stateByID(state)
	if !ok || info.Name == "" {
		return false
	}
	switch info.Name {
	case "minecraft:obsidian", "minecraft:crying_obsidian",
		"minecraft:respawn_anchor", "minecraft:reinforced_deepslate":
		return false
	case "minecraft:piston", "minecraft:sticky_piston":
		return info.Properties["extended"] != "true"
	}
	if isPistonUnbreakableOrBlockReaction(info.Name) {
		return false
	}
	if isPistonDestroyOnPush(state) {
		return allowDestroy
	}
	if strings.HasSuffix(info.Name, "_glazed_terracotta") {
		return moveDir == pistonActionDir
	}
	return canPistonPushBlock(state)
}

func TestPistonLUTParityAllStates(t *testing.T) {
	ensurePistonTables()

	slime := mustPistonPerfState(t, "minecraft:slime_block", nil)
	honey := mustPistonPerfState(t, "minecraft:honey_block", nil)

	checkState := func(st uint16) {
		info, ok := stateByID(st)
		wantSticky := ok && (info.Name == "minecraft:slime_block" || info.Name == "minecraft:honey_block")
		if got := IsStickyBlock(st); got != wantSticky {
			t.Fatalf("IsStickyBlock(%d %s) = %v, want %v", st, info.Name, got, wantSticky)
		}

		wantGlazed := ok && strings.HasSuffix(info.Name, "_glazed_terracotta")
		if got := IsGlazedTerracotta(st); got != wantGlazed {
			t.Fatalf("IsGlazedTerracotta(%d %s) = %v, want %v", st, info.Name, got, wantGlazed)
		}

		wantMP := ok && info.Name == "minecraft:moving_piston"
		if got := IsMovingPistonBlock(st); got != wantMP {
			t.Fatalf("IsMovingPistonBlock(%d %s) = %v, want %v", st, info.Name, got, wantMP)
		}

		wantCanStick := !(isAirState(st) || wantGlazed || isPistonDestroyOnPush(st)) && canPistonPushBlock(st)
		if got := CanStickToStickyBlock(st); got != wantCanStick {
			t.Fatalf("CanStickToStickyBlock(%d %s) = %v, want %v", st, info.Name, got, wantCanStick)
		}

		for _, allowDestroy := range []bool{false, true} {
			for _, actionDir := range []string{"east", "west"} {
				want := refCanPistonPushBlockInDirection(st, "east", allowDestroy, actionDir)
				if got := CanPistonPushBlockInDirection(st, "east", allowDestroy, actionDir); got != want {
					t.Fatalf("CanPistonPushBlockInDirection(%d %s, allowDestroy=%v, actionDir=%s) = %v, want %v",
						st, info.Name, allowDestroy, actionDir, got, want)
				}
			}
		}

		// Pairwise stickiness against slime, honey, and stone.
		wantStickSlime := ok && info.Name != "minecraft:honey_block"
		if got := CanBlocksStickToEachOther(st, slime); got != wantStickSlime {
			t.Fatalf("CanBlocksStickToEachOther(%d %s, slime) = %v, want %v", st, info.Name, got, wantStickSlime)
		}
		wantStickHoney := ok && info.Name != "minecraft:slime_block"
		if got := CanBlocksStickToEachOther(st, honey); got != wantStickHoney {
			t.Fatalf("CanBlocksStickToEachOther(%d %s, honey) = %v, want %v", st, info.Name, got, wantStickHoney)
		}
		wantStickStone := ok && wantSticky
		if got := CanBlocksStickToEachOther(st, StateStone); got != wantStickStone {
			t.Fatalf("CanBlocksStickToEachOther(%d %s, stone) = %v, want %v", st, info.Name, got, wantStickStone)
		}

		// Non-source FinalBlockState parity.
		be := PistonMovingBlockEntity{MovedState: st, Facing: "east", Extending: true, IsSourcePiston: false}
		wantFinal := st
		if wantMP {
			wantFinal = StateAir
		} else if isWaterloggedState(st) {
			if unw, ok := SetWaterlogged(st, false); ok {
				wantFinal = unw
			}
		}
		if got := be.FinalBlockState(); got != wantFinal {
			t.Fatalf("non-source FinalBlockState(%d %s) = %d, want %d", st, info.Name, got, wantFinal)
		}
	}

	for id := 0; id < totalBlockStates; id++ {
		checkState(uint16(id))
	}
	// Out-of-range invalid state IDs.
	checkState(uint16(totalBlockStates))
	checkState(65535)

	if CanBlocksStickToEachOther(slime, honey) || CanBlocksStickToEachOther(honey, slime) {
		t.Fatal("slime and honey must never stick to each other")
	}
	if CanBlocksStickToEachOther(slime, 65535) {
		t.Fatal("slime must not stick to invalid state ID 65535")
	}

	// MovingPistonBlockState and source FinalBlockState across all 6 directions.
	for _, dir := range []string{"down", "up", "north", "south", "west", "east"} {
		for _, isSticky := range []bool{false, true} {
			pType := "normal"
			baseName := "minecraft:piston"
			if isSticky {
				pType = "sticky"
				baseName = "minecraft:sticky_piston"
			}
			wantMP := mustPistonPerfState(t, "minecraft:moving_piston", map[string]string{
				"facing": dir, "type": pType,
			})
			if got := MovingPistonBlockState(dir, isSticky); got != wantMP {
				t.Fatalf("MovingPistonBlockState(%s, %v) = %d, want %d", dir, isSticky, got, wantMP)
			}
			if got := MovingPistonBlockState(" "+strings.ToUpper(dir)+" ", isSticky); got != wantMP {
				t.Fatalf("MovingPistonBlockState normalized(%s, %v) = %d, want %d", dir, isSticky, got, wantMP)
			}

			extBase := mustPistonPerfState(t, baseName, map[string]string{
				"facing": dir, "extended": "true",
			})
			retBase := mustPistonPerfState(t, baseName, map[string]string{
				"facing": dir, "extended": "false",
			})
			wantHead := mustPistonPerfState(t, "minecraft:piston_head", map[string]string{
				"facing": dir, "type": pType, "short": "false",
			})

			extBE := PistonMovingBlockEntity{MovedState: extBase, Facing: dir, Extending: true, IsSourcePiston: true}
			if got := extBE.FinalBlockState(); got != wantHead {
				t.Fatalf("source extending FinalBlockState(%s, sticky=%v) = %d, want %d", dir, isSticky, got, wantHead)
			}
			retBE := PistonMovingBlockEntity{MovedState: extBase, Facing: dir, Extending: false, IsSourcePiston: true}
			if got := retBE.FinalBlockState(); got != retBase {
				t.Fatalf("source retracting FinalBlockState(%s, sticky=%v) = %d, want %d", dir, isSticky, got, retBase)
			}
		}
	}

	// Fast NBT builder matches ToNBT() byte-for-byte.
	slab := mustPistonPerfState(t, "minecraft:oak_slab", map[string]string{
		"type": "bottom", "waterlogged": "true",
	})
	samples := []PistonMovingBlockEntity{
		{X: 1, Y: 64, Z: -3, MovedState: StateStone, Facing: "east", Extending: true, IsSourcePiston: false, Progress: 0, ProgressO: 0},
		{X: 2, Y: 65, Z: 4, MovedState: slab, Facing: "west", Extending: false, IsSourcePiston: false, Progress: 0.5, ProgressO: 0},
		{X: -5, Y: 70, Z: 9, MovedState: mustPistonPerfState(t, "minecraft:sticky_piston", map[string]string{"facing": "up", "extended": "true"}), Facing: "up", Extending: true, IsSourcePiston: true, Progress: 1.0, ProgressO: 0.5},
	}
	for i, sample := range samples {
		wantBuf, err := nbt.MarshalErr(sample.ToNBT())
		if err != nil {
			t.Fatalf("sample %d ToNBT encode: %v", i, err)
		}
		gotBuf, err := nbt.MarshalErr(pistonMovingBEToNBTFast(sample))
		if err != nil {
			t.Fatalf("sample %d fast NBT encode: %v", i, err)
		}
		if !bytes.Equal(gotBuf, wantBuf) {
			t.Fatalf("sample %d fast NBT bytes differ from ToNBT()", i)
		}
	}
}

func TestPistonBatchedLightParityAcrossChunkBoundary(t *testing.T) {
	cBatch := newWarmedPistonPerfCache(2)
	defer cBatch.Close()
	cRef := newWarmedPistonPerfCache(2)
	defer cRef.Close()

	y := FlatSurfaceY + 3
	stickyEast := mustPistonPerfState(t, "minecraft:sticky_piston", map[string]string{
		"facing": "east", "extended": "false",
	})
	slime := mustPistonPerfState(t, "minecraft:slime_block", nil)
	glowstone := mustPistonPerfState(t, "minecraft:glowstone", nil)
	lever := mustPistonPerfState(t, "minecraft:lever", map[string]string{
		"face": "wall", "facing": "north", "powered": "false",
	})

	// Place sticky piston at x=14 pushing slime + glowstone + stone across chunk boundary x=15 -> x=16.
	setup := []struct {
		x, y, z int
		st      uint16
	}{
		{14, y, 8, stickyEast},
		{15, y, 8, slime},
		{16, y, 8, glowstone},
		{15, y + 1, 8, StateStone},
		{15, y, 9, StateStone},
		{14, y, 7, lever},
	}
	for _, s := range setup {
		cBatch.ApplyBlockWithUpdates(s.x, s.y, s.z, s.st)
		cRef.SetBlockWithLight(s.x, s.y, s.z, s.st)
	}
	cBatch.FlushBlockUpdates(10)

	// Extend piston in cBatch.
	cBatch.ToggleLever(14, y, 7)
	cBatch.StepBlockUpdates(PistonTickDelay)

	// Mirror resulting block states into cRef using single-block SetBlockWithLight.
	for x := 12; x <= 20; x++ {
		for yy := y - 2; yy <= y+3; yy++ {
			for z := 5; z <= 11; z++ {
				cRef.SetBlockWithLight(x, yy, z, cBatch.GetBlock(x, yy, z))
			}
		}
	}

	assertLightMatch := func(phase string) {
		t.Helper()
		for x := 10; x <= 22; x++ {
			for yy := y - 2; yy <= y+3; yy++ {
				for z := 4; z <= 12; z++ {
					gb := cBatch.GetBlock(x, yy, z)
					rb := cRef.GetBlock(x, yy, z)
					if gb != rb {
						t.Fatalf("%s block mismatch at (%d,%d,%d): got %s want %s", phase, x, yy, z, stateLabel(gb), stateLabel(rb))
					}
					chB, err := cBatch.chunkAtErr(int32(x>>4), int32(z>>4))
					if err != nil {
						t.Fatalf("cBatch chunkAtErr: %v", err)
					}
					chR, err := cRef.chunkAtErr(int32(x>>4), int32(z>>4))
					if err != nil {
						t.Fatalf("cRef chunkAtErr: %v", err)
					}
					chB.mu.RLock()
					bSky := chB.getLight(false, x&15, yy, z&15)
					bBlk := chB.getLight(true, x&15, yy, z&15)
					chB.mu.RUnlock()
					chR.mu.RLock()
					rSky := chR.getLight(false, x&15, yy, z&15)
					rBlk := chR.getLight(true, x&15, yy, z&15)
					chR.mu.RUnlock()
					if bSky != rSky || bBlk != rBlk {
						t.Fatalf("%s light mismatch at (%d,%d,%d): got (sky=%d,blk=%d), want (sky=%d,blk=%d)",
							phase, x, yy, z, bSky, bBlk, rSky, rBlk)
					}
				}
			}
		}
	}
	assertLightMatch("after-extend")

	// Retract piston in cBatch and re-verify light parity.
	cBatch.ToggleLever(14, y, 7)
	cBatch.StepBlockUpdates(PistonTickDelay)
	for x := 12; x <= 20; x++ {
		for yy := y - 2; yy <= y+3; yy++ {
			for z := 5; z <= 11; z++ {
				cRef.SetBlockWithLight(x, yy, z, cBatch.GetBlock(x, yy, z))
			}
		}
	}
	assertLightMatch("after-retract")
}

func TestPistonResolverBackwardChainLimitAndCollisionReorder(t *testing.T) {
	c := newWarmedPistonPerfCache(2)
	defer c.Close()
	y := FlatSurfaceY + 3

	stickyEast := mustPistonPerfState(t, "minecraft:sticky_piston", map[string]string{
		"facing": "east", "extended": "false",
	})
	slime := mustPistonPerfState(t, "minecraft:slime_block", nil)

	// 1. Horseshoe slime structure that triggers reorderListAtCollision:
	// Piston at (0, y, 0) facing east:
	//   (1, y, 0) slime -> (1, y, 1) slime -> (2, y, 1) slime -> (3, y, 1) slime
	//   -> (3, y, 0) slime -> (2, y, 0) slime (back-walk collides with (1,y,0) / forward collides with (3,y,0)!)
	c.SetBlock(0, y, 0, stickyEast)
	c.SetBlock(1, y, 0, slime)
	c.SetBlock(1, y, 1, slime)
	c.SetBlock(2, y, 1, slime)
	c.SetBlock(3, y, 1, slime)
	c.SetBlock(3, y, 0, slime)
	c.SetBlock(2, y, 0, StateStone)

	toPush, toDestroy, ok := c.ResolvePistonStructure(0, y, 0, "east", true)
	if !ok || len(toPush) != 6 || len(toDestroy) != 0 {
		t.Fatalf("horseshoe ResolvePistonStructure: ok=%v push=%d destroy=%d, want ok=true push=6 destroy=0",
			ok, len(toPush), len(toDestroy))
	}

	// Verify 13-block backward-stuck slime branch fails cleanly without panic.
	// Piston at (20, y, 0) facing east: slime at (21, y, 0), branch at (21, y, 1) with 12 slime behind it along -X (20..9, y, 1).
	c.SetBlock(20, y, 0, stickyEast)
	c.SetBlock(21, y, 0, slime)
	for x := 21; x >= 10; x-- {
		c.SetBlock(x, y, 1, slime) // 12 blocks in branch + 1 at (21,y,0) = 13 total!
	}
	if _, _, ok := c.ResolvePistonStructure(20, y, 0, "east", true); ok {
		t.Fatal("13-block backward-stuck slime chain must fail (> MaxPistonPushBlocks)")
	}
	// Remove farthest block -> 12 blocks total -> must succeed!
	c.SetBlock(10, y, 1, StateAir)
	tp, _, ok := c.ResolvePistonStructure(20, y, 0, "east", true)
	if !ok || len(tp) != 12 {
		t.Fatalf("12-block backward-stuck slime chain: ok=%v len=%d, want ok=true len=12", ok, len(tp))
	}

	// 2. UnloadChunkMovingPistons reconciles ActiveMovingPistonCount cleanly to 0.
	c.SetPistonMovingBlockEntity(NewPistonMovingBlockEntity(5, y, 5, StateStone, "east", true, false))
	if got := c.ActiveMovingPistonCount(); got != 1 {
		t.Fatalf("ActiveMovingPistonCount = %d, want 1", got)
	}
	unloaded := c.UnloadChunkMovingPistons(0, 0)
	if len(unloaded) != 1 {
		t.Fatalf("UnloadChunkMovingPistons len = %d, want 1", len(unloaded))
	}
	if got := c.ActiveMovingPistonCount(); got != 0 {
		t.Fatalf("ActiveMovingPistonCount after unload = %d, want 0", got)
	}
}

func TestPistonConcurrentTicksPushesAndCloseRace(t *testing.T) {
	c := newWarmedPistonPerfCache(2)
	y := FlatSurfaceY + 3

	stickyEast := mustPistonPerfState(t, "minecraft:sticky_piston", map[string]string{
		"facing": "east", "extended": "false",
	})
	slime := mustPistonPerfState(t, "minecraft:slime_block", nil)
	lever := mustPistonPerfState(t, "minecraft:lever", map[string]string{
		"face": "wall", "facing": "north", "powered": "false",
	})

	// Two independent pistons in different chunks/lanes.
	for _, z := range []int{4, 12} {
		c.ApplyBlockWithUpdates(4, y, z, stickyEast)
		c.ApplyBlockWithUpdates(5, y, z, slime)
		c.ApplyBlockWithUpdates(5, y+1, z, StateStone)
		c.ApplyBlockWithUpdates(4, y, z-1, lever)
	}
	c.FlushBlockUpdates(10)

	var wg sync.WaitGroup
	// Goroutine 1: toggles levers & triggers piston extend/retract.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			c.ToggleLever(4, y, 3)
			c.ToggleLever(4, y, 11)
		}
	}()
	// Goroutine 2: ticks block updates / moving pistons concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			c.TickBlockUpdates()
		}
	}()
	// Goroutine 3: reads resolver, QC power, and active moving piston queries concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			_ = c.IsPistonPowered(4, y, 4, "east")
			_, _, _ = c.ResolvePistonStructure(4, y, 4, "east", true)
			_ = c.ActiveMovingPistonCount()
			_, _ = c.GetPistonMovingBlockEntityAt(5, y, 4)
		}
	}()
	// Goroutine 4: creates and closes short-lived caches with active moving pistons concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			tmp := NewCache(-1, GenerateFlat)
			tmp.SetPistonMovingBlockEntity(NewPistonMovingBlockEntity(2, y, 2, StateStone, "up", true, false))
			var res BlockUpdateResult
			tmp.stepAllMovingPistons(uint64(i+1), &res)
			tmp.Close()
		}
	}()

	wg.Wait()
	c.FlushBlockUpdates(10)
	c.Close()

	if got := globalActiveMovingPistons.Load(); got != 0 {
		t.Fatalf("globalActiveMovingPistons after closing all test caches = %d, want 0", got)
	}
}
