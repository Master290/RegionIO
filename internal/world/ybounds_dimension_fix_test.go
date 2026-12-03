package world

import (
	"math/rand"
	"testing"
)

func newYBoundsTestCache(t *testing.T, dt DimensionType) *Cache {
	t.Helper()
	biome := BiomePlains
	switch dt.Name {
	case DimensionNether:
		biome = BiomeNetherWastes
	case DimensionEnd:
		biome = BiomeTheEnd
	}
	c := NewCache(-1, func(cx, cz int32) *Chunk {
		return NewDimensionChunk(cx, cz, biome, dt)
	})
	c.SetDimensionType(dt)
	t.Cleanup(c.Close)
	return c
}

func mustStateID(t *testing.T, name string, props map[string]string) uint16 {
	t.Helper()
	st, ok := nameToStateID(name, props)
	if !ok {
		t.Fatalf("failed to resolve block state %s %v", name, props)
	}
	return st
}

func TestYBoundsDimensionCacheAndChunkHelpers(t *testing.T) {
	ow := newYBoundsTestCache(t, OverworldDimensionType)
	nether := newYBoundsTestCache(t, NetherDimensionType)
	end := newYBoundsTestCache(t, EndDimensionType)

	if ow.MinY() != -64 || ow.MaxY() != 320 {
		t.Fatalf("overworld bounds = [%d, %d), want [-64, 320)", ow.MinY(), ow.MaxY())
	}
	if nether.MinY() != 0 || nether.MaxY() != 256 {
		t.Fatalf("nether bounds = [%d, %d), want [0, 256)", nether.MinY(), nether.MaxY())
	}
	if end.MinY() != 0 || end.MaxY() != 256 {
		t.Fatalf("end bounds = [%d, %d), want [0, 256)", end.MinY(), end.MaxY())
	}

	// Overworld accepts -64 and 319; rejects -65 and 320.
	if !ow.SetBlock(0, -64, 0, StateStone) || ow.GetBlock(0, -64, 0) != StateStone {
		t.Fatal("overworld should allow y=-64")
	}
	if !ow.SetBlock(0, 319, 0, StateStone) || ow.GetBlock(0, 319, 0) != StateStone {
		t.Fatal("overworld should allow y=319")
	}
	if ow.SetBlock(0, -65, 0, StateStone) || ow.SetBlock(0, 320, 0, StateStone) {
		t.Fatal("overworld should reject y=-65 and y=320")
	}

	// Nether and End accept [0, 256) and reject -1 and 256, both via Cache and direct Chunk API.
	for _, tc := range []struct {
		name string
		c    *Cache
	}{
		{"nether", nether},
		{"end", end},
	} {
		if !tc.c.SetBlock(0, 0, 0, StateStone) || tc.c.GetBlock(0, 0, 0) != StateStone {
			t.Fatalf("%s should allow y=0", tc.name)
		}
		if !tc.c.SetBlock(0, 255, 0, StateStone) || tc.c.GetBlock(0, 255, 0) != StateStone {
			t.Fatalf("%s should allow y=255", tc.name)
		}
		if tc.c.SetBlock(0, -1, 0, StateStone) || tc.c.SetBlock(0, 256, 0, StateStone) {
			t.Fatalf("%s should reject y=-1 and y=256", tc.name)
		}
		ch := tc.c.chunkAt(0, 0)
		ch.SetBlock(1, -1, 1, StateStone)
		ch.SetBlock(1, 256, 1, StateStone)
		if ch.GetBlock(1, -1, 1) != StateAir || ch.GetBlock(1, 256, 1) != StateAir {
			t.Fatalf("%s chunk should ignore direct SetBlock outside [0,256)", tc.name)
		}
	}
}

func TestYBoundsDimensionFluidsRespectVerticalLimits(t *testing.T) {
	// Helper to ring a column with stone walls so fluid flows vertically without flooding distant chunks.
	encloseColumn := func(c *Cache, cx, cz, yMin, yMax int) {
		for y := yMin; y <= yMax; y++ {
			c.SetBlock(cx-1, y, cz, StateStone)
			c.SetBlock(cx+1, y, cz, StateStone)
			c.SetBlock(cx, y, cz-1, StateStone)
			c.SetBlock(cx, y, cz+1, StateStone)
		}
	}

	// End (0..256): water placed at y=1 flows down to y=0, and does NOT flow to y=-1.
	end := newYBoundsTestCache(t, EndDimensionType)
	encloseColumn(end, 4, 4, 0, 1)
	if ok, _ := end.ApplyBlockWithUpdates(4, 1, 4, StateWater); !ok {
		t.Fatal("failed to place water in End at y=1")
	}
	end.StepBlockUpdates(20)
	if !hasWaterFluid(end.GetBlock(4, 0, 4)) {
		t.Fatalf("expected water to flow to y=0 in End, got %d", end.GetBlock(4, 0, 4))
	}
	if end.GetBlock(4, -1, 4) != StateAir {
		t.Fatalf("water must not flow to y=-1 in End, got %d", end.GetBlock(4, -1, 4))
	}
	if end.HasPendingBlockUpdate(4, -1, 4, UpdateFluid) {
		t.Fatal("fluid update must not be scheduled at y=-1 in End")
	}

	// Nether (0..256): lava placed at y=1 flows down to y=0, never below y=0 or above y=255.
	nether := newYBoundsTestCache(t, NetherDimensionType)
	encloseColumn(nether, 4, 4, 0, 1)
	encloseColumn(nether, 8, 8, 254, 255)
	nether.SetBlock(8, 254, 8, StateStone)
	if ok, _ := nether.ApplyBlockWithUpdates(4, 1, 4, StateLava); !ok {
		t.Fatal("failed to place lava in Nether at y=1")
	}
	if ok, _ := nether.ApplyBlockWithUpdates(8, 255, 8, StateLava); !ok {
		t.Fatal("failed to place lava in Nether at y=255")
	}
	nether.StepBlockUpdates(20)
	if !isLavaBlock(nether.GetBlock(4, 0, 4)) {
		t.Fatalf("expected lava to reach y=0 in Nether, got %d", nether.GetBlock(4, 0, 4))
	}
	if nether.GetBlock(4, -1, 4) != StateAir {
		t.Fatalf("lava must not flow to y=-1 in Nether, got %d", nether.GetBlock(4, -1, 4))
	}
	if nether.GetBlock(8, 256, 8) != StateAir {
		t.Fatalf("lava must not flow to y=256 in Nether, got %d", nether.GetBlock(8, 256, 8))
	}
	if _, _, ok, _ := nether.CycleLightBlockLevelAt(0, -1, 0); ok {
		t.Fatal("CycleLightBlockLevelAt should reject y=-1 in Nether")
	}

	// Overworld (-64..320): water at y=-63 flows down to y=-64 (below y=0!).
	ow := newYBoundsTestCache(t, OverworldDimensionType)
	encloseColumn(ow, 4, 4, -64, -63)
	if ok, _ := ow.ApplyBlockWithUpdates(4, -63, 4, StateWater); !ok {
		t.Fatal("failed to place water in Overworld at y=-63")
	}
	ow.StepBlockUpdates(20)
	if !hasWaterFluid(ow.GetBlock(4, -64, 4)) {
		t.Fatalf("expected water to flow down to y=-64 in Overworld, got %d", ow.GetBlock(4, -64, 4))
	}
}

func TestYBoundsDimensionFallingBlocksDespawnAtMinY(t *testing.T) {
	// Nether (0..256): sand at y=1 with empty column falls below y=0 and despawns
	// once FallingBlockOutOfBoundsTicks (100) elapses (well before 600-tick max lifetime).
	nether := newYBoundsTestCache(t, NetherDimensionType)
	nether.SetBlock(5, 1, 5, StateSand)
	nether.ScheduleBlockUpdate(5, 1, 5, UpdateFalling, 1)

	nether.StepBlockUpdates(3)
	if nether.GetBlock(5, 1, 5) != StateAir {
		t.Fatalf("expected sand at (5,1,5) to begin falling, got %d", nether.GetBlock(5, 1, 5))
	}
	nether.StepBlockUpdates(FallingBlockOutOfBoundsTicks + 5)
	if nether.ActiveFallingBlockCount() != 0 {
		t.Fatalf("expected 0 active falling blocks in Nether after void despawn, got %d", nether.ActiveFallingBlockCount())
	}
	if nether.GetBlock(5, 0, 5) != StateAir || nether.GetBlock(5, -1, 5) != StateAir {
		t.Fatalf("expected sand to despawn in Nether void, got y0=%d y-1=%d", nether.GetBlock(5, 0, 5), nether.GetBlock(5, -1, 5))
	}
	if landY := nether.findFallingLandingY(5, 3, 5); landY != 0 {
		t.Fatalf("findFallingLandingY in Nether empty column = %d, want 0", landY)
	}

	// Direct minY comparison at y=-5 with Time=FallingBlockOutOfBoundsTicks:
	// Nether (minY=0) despawns it on the next tick, Overworld (minY=-64) keeps it alive!
	nether.SpawnFallingBlockEntity(FallingBlockEntitySnapshot{
		X: 2.5, Y: -5.0, Z: 2.5, BlockState: StateSand, Time: FallingBlockOutOfBoundsTicks, DropItem: true,
	})
	nether.StepBlockUpdates(1)
	if nether.ActiveFallingBlockCount() != 0 {
		t.Fatalf("Nether should despawn falling block at y=-5 after %d ticks, active=%d", FallingBlockOutOfBoundsTicks+1, nether.ActiveFallingBlockCount())
	}

	ow := newYBoundsTestCache(t, OverworldDimensionType)
	ow.SpawnFallingBlockEntity(FallingBlockEntitySnapshot{
		X: 2.5, Y: -5.0, Z: 2.5, BlockState: StateSand, Time: FallingBlockOutOfBoundsTicks, DropItem: true,
	})
	ow.StepBlockUpdates(1)
	if ow.ActiveFallingBlockCount() != 1 {
		t.Fatalf("Overworld should keep falling block alive at y=-5 (above minY=-64), active=%d", ow.ActiveFallingBlockCount())
	}

	// Overworld (-64..320): sand at y=1 falls past y=0 and lands on stone at y=-10.
	ow.SetBlock(5, -10, 5, StateStone)
	ow.SetBlock(5, 1, 5, StateSand)
	ow.ScheduleBlockUpdate(5, 1, 5, UpdateFalling, 1)
	if landY := ow.findFallingLandingY(5, 1, 5); landY != -9 {
		t.Fatalf("findFallingLandingY in Overworld = %d, want -9", landY)
	}
	ow.StepBlockUpdates(60)
	if ow.GetBlock(5, -9, 5) != StateSand {
		t.Fatalf("expected sand in Overworld to land at y=-9, got %d", ow.GetBlock(5, -9, 5))
	}
}

func TestYBoundsDimensionBlockUpdatesAndSupportCascades(t *testing.T) {
	nether := newYBoundsTestCache(t, NetherDimensionType)
	ow := newYBoundsTestCache(t, OverworldDimensionType)

	// Scheduler rejects out-of-bounds Y in Nether, accepts -64 and 319 in Overworld.
	nether.ScheduleBlockUpdateWithPriority(0, -1, 0, UpdateFluid, 1, TickPriorityNormal)
	nether.ScheduleBlockUpdateWithPriority(0, 256, 0, UpdateFluid, 1, TickPriorityNormal)
	if nether.HasPendingBlockUpdate(0, -1, 0, UpdateFluid) || nether.HasPendingBlockUpdate(0, 256, 0, UpdateFluid) {
		t.Fatal("scheduler must reject out-of-bounds updates in Nether")
	}
	imported := nether.ImportChunkScheduledBlockTicks(0, 0, []ScheduledBlockTickEntry{
		{X: 0, Y: -1, Z: 0, Kind: UpdateFluid, Delay: 1},
		{X: 0, Y: 0, Z: 0, Kind: UpdateFluid, Delay: 1},
		{X: 0, Y: 256, Z: 0, Kind: UpdateFluid, Delay: 1},
	})
	if imported != 1 {
		t.Fatalf("Nether imported %d ticks, want 1", imported)
	}

	ow.ScheduleBlockUpdateWithPriority(0, -64, 0, UpdateFluid, 1, TickPriorityNormal)
	ow.ScheduleBlockUpdateWithPriority(0, 319, 0, UpdateFluid, 1, TickPriorityNormal)
	if !ow.HasPendingBlockUpdate(0, -64, 0, UpdateFluid) || !ow.HasPendingBlockUpdate(0, 319, 0, UpdateFluid) {
		t.Fatal("scheduler should accept y=-64 and y=319 in Overworld")
	}

	if ok, _ := nether.BreakBlockWithUpdates(0, -1, 0); ok {
		t.Fatal("BreakBlockWithUpdates must reject y=-1 in Nether")
	}

	// Floor-supported block (torch) at y=0 fails survival in Nether (y <= minY),
	// whereas in Overworld at y=0 on stone at y=-1 it survives.
	torch := mustStateID(t, "minecraft:torch", nil)
	if nether.CanBlockSurviveAt(2, 0, 2, torch) {
		t.Fatal("torch at y=0 must not survive in Nether (no floor below minY)")
	}
	ow.SetBlock(2, -1, 2, StateStone)
	if !ow.CanBlockSurviveAt(2, 0, 2, torch) {
		t.Fatal("torch at y=0 on stone at y=-1 should survive in Overworld")
	}

	// Ceiling-mounted hanging lantern at y=255 fails survival in Nether (y+1 >= maxY),
	// whereas in Overworld under stone at y=256 it survives.
	hangingLantern := mustStateID(t, "minecraft:lantern", map[string]string{"hanging": "true", "waterlogged": "false"})
	if nether.CanBlockSurviveAt(2, 255, 2, hangingLantern) {
		t.Fatal("hanging lantern at y=255 must not survive in Nether")
	}
	ow.SetBlock(2, 256, 2, StateStone)
	if !ow.CanBlockSurviveAt(2, 255, 2, hangingLantern) {
		t.Fatal("hanging lantern at y=255 under stone at y=256 should survive in Overworld")
	}
}

func TestYBoundsDimensionPistonsRespectMinAndMaxY(t *testing.T) {
	pistonDown := mustStateID(t, "minecraft:piston", map[string]string{"facing": "down", "extended": "false"})
	pistonUp := mustStateID(t, "minecraft:piston", map[string]string{"facing": "up", "extended": "false"})
	redstoneBlock := mustStateID(t, "minecraft:redstone_block", nil)

	// Nether (0..256): cannot push stone down out of y=0 or up out of y=255.
	nether := newYBoundsTestCache(t, NetherDimensionType)
	nether.SetBlock(4, 1, 4, pistonDown)
	nether.SetBlock(4, 0, 4, StateStone)
	nether.ApplyBlockWithUpdates(5, 1, 4, redstoneBlock)
	nether.StepBlockUpdates(8)
	if nether.GetBlock(4, 0, 4) != StateStone || nether.GetBlock(4, -1, 4) != StateAir {
		t.Fatalf("Nether piston must not push below y=0: y0=%d y-1=%d", nether.GetBlock(4, 0, 4), nether.GetBlock(4, -1, 4))
	}

	nether.SetBlock(8, 254, 8, pistonUp)
	nether.SetBlock(8, 255, 8, StateStone)
	nether.ApplyBlockWithUpdates(9, 254, 8, redstoneBlock)
	nether.StepBlockUpdates(8)
	if nether.GetBlock(8, 255, 8) != StateStone || nether.GetBlock(8, 256, 8) != StateAir {
		t.Fatalf("Nether piston must not push above y=255: y255=%d y256=%d", nether.GetBlock(8, 255, 8), nether.GetBlock(8, 256, 8))
	}

	// Overworld (-64..320): CAN push stone down from y=0 to y=-1, and up from y=255 to y=256.
	ow := newYBoundsTestCache(t, OverworldDimensionType)
	ow.SetBlock(4, 1, 4, pistonDown)
	ow.SetBlock(4, 0, 4, StateStone)
	ow.ApplyBlockWithUpdates(5, 1, 4, redstoneBlock)
	ow.StepBlockUpdates(8)
	if ow.GetBlock(4, -1, 4) != StateStone {
		t.Fatalf("Overworld piston should push stone from y=0 to y=-1, got %d", ow.GetBlock(4, -1, 4))
	}

	ow.SetBlock(8, 254, 8, pistonUp)
	ow.SetBlock(8, 255, 8, StateStone)
	ow.ApplyBlockWithUpdates(9, 254, 8, redstoneBlock)
	ow.StepBlockUpdates(8)
	if ow.GetBlock(8, 256, 8) != StateStone {
		t.Fatalf("Overworld piston should push stone from y=255 to y=256, got %d", ow.GetBlock(8, 256, 8))
	}
}

func TestYBoundsDimensionRedstoneObserversFireSculkCopperFarmingTNT(t *testing.T) {
	end := newYBoundsTestCache(t, EndDimensionType)
	nether := newYBoundsTestCache(t, NetherDimensionType)
	ow := newYBoundsTestCache(t, OverworldDimensionType)
	rng := rand.New(rand.NewSource(42))

	// Redstone & Observers
	if end.RedstonePowerAt(0, -1, 0) != 0 || end.RedstonePowerAt(0, 256, 0) != 0 {
		t.Fatal("End RedstonePowerAt must return 0 out of bounds")
	}
	if ok, _ := end.ToggleLever(0, -1, 0); ok {
		t.Fatal("End ToggleLever must reject y=-1")
	}
	if ok, _ := end.PressButton(0, 256, 0); ok {
		t.Fatal("End PressButton must reject y=256")
	}
	dispenser := mustStateID(t, "minecraft:dispenser", map[string]string{"facing": "north", "triggered": "false"})
	end.SetBlock(2, 255, 2, dispenser)
	if end.IsDispenserPowered(2, 255, 2) {
		t.Fatal("unpowered dispenser at y=255 in End should not be powered")
	}
	obs := mustStateID(t, "minecraft:observer", map[string]string{"facing": "down", "powered": "false"})
	end.SetBlock(3, 0, 3, obs)
	end.UpdateNeighbors(3, 0, 3)
	if n := end.ImportObserverRuntimeEntries([]ObserverRuntimeSnapshot{
		{X: 3, Y: -1, Z: 3, RetriggerOnFinish: true},
		{X: 3, Y: 0, Z: 3, RetriggerOnFinish: true},
		{X: 3, Y: 256, Z: 3, RetriggerOnFinish: true},
	}); n != 1 {
		t.Fatalf("End imported %d observer triggers, want 1", n)
	}

	// Fire
	soulSand := mustStateID(t, "minecraft:soul_sand", nil)
	nether.SetBlock(4, 0, 4, soulSand)
	if nether.CanSoulFireSurviveAt(4, 0, 4) {
		t.Fatal("soul fire at y=0 must not survive in Nether (y <= minY)")
	}
	if !nether.CanSoulFireSurviveAt(4, 1, 4) {
		t.Fatal("soul fire at y=1 on soul_sand at y=0 should survive in Nether")
	}
	if nether.CanFireSurviveAt(4, -1, 4) || nether.CanFireSurviveAt(4, 256, 4) {
		t.Fatal("fire must not survive outside [0, 256) in Nether")
	}
	nether.SetBlock(6, 255, 6, StateLava)
	for i := 0; i < 10; i++ {
		nether.RandomTickLavaAt(6, 255, 6, rng)
	}
	if nether.GetBlock(6, 256, 6) != StateAir {
		t.Fatalf("lava at y=255 must not ignite y=256 in Nether, got %d", nether.GetBlock(6, 256, 6))
	}

	// Sculk
	sculkVein := mustStateID(t, "minecraft:sculk_vein", map[string]string{
		"down": "true", "up": "false", "north": "false", "south": "false", "east": "false", "west": "false", "waterlogged": "false",
	})
	end.SetBlock(7, 0, 7, sculkVein)
	end.UpdateNeighbors(7, 0, 7)
	if end.CalibratedSculkSensorInputPower(7, -1, 7) != 0 || end.CalibratedSculkSensorInputPower(7, 256, 7) != 0 {
		t.Fatal("CalibratedSculkSensorInputPower must return 0 outside [0, 256) in End")
	}

	// Copper
	if ok, _ := nether.PlaceCopperDoorAt(10, 255, 10, "minecraft:copper_door", "north", "left"); ok {
		t.Fatal("PlaceCopperDoorAt at y=255 must fail in Nether (upper half would be at 256)")
	}
	if ok, _ := ow.PlaceCopperDoorAt(10, 255, 10, "minecraft:copper_door", "north", "left"); !ok {
		t.Fatal("PlaceCopperDoorAt at y=255 should succeed in Overworld")
	}
	if chance := ComputeCopperOxidationChance(nether, 10, -1, 10); chance != 0 {
		t.Fatalf("ComputeCopperOxidationChance at y=-1 in Nether = %v, want 0", chance)
	}

	// Vines & Farming & Archaeology spreading
	weepingTip := mustStateID(t, "minecraft:weeping_vines", map[string]string{"age": "0"})
	twistingTip := mustStateID(t, "minecraft:twisting_vines", map[string]string{"age": "0"})
	nether.SetBlock(12, 0, 12, weepingTip)
	if grown, _ := nether.BoneMealNetherVinesAt(12, 0, 12, 3, rng); grown != 0 {
		t.Fatalf("weeping vines at y=0 must not grow below minY in Nether, grew %d", grown)
	}
	nether.SetBlock(13, 255, 13, twistingTip)
	if grown, _ := nether.BoneMealNetherVinesAt(13, 255, 13, 3, rng); grown != 0 {
		t.Fatalf("twisting vines at y=255 must not grow above maxY-1 in Nether, grew %d", grown)
	}
	if grown, _ := nether.RandomTickWeepingVinesAt(12, 0, 12, rng); grown {
		t.Fatal("RandomTickWeepingVinesAt at y=0 must not grow in Nether")
	}
	if grown, _ := nether.RandomTickTwistingVinesAt(13, 255, 13, rng); grown {
		t.Fatal("RandomTickTwistingVinesAt at y=255 must not grow in Nether")
	}
	nether.RandomTickChunk(0, 0, 3)

	// TNT & Explosions
	tnt := mustStateID(t, "minecraft:tnt", map[string]string{"unstable": "false"})
	nether.SetBlock(14, 0, 14, tnt)
	if ok, _ := nether.PrimeTNTAt(14, -1, 14, TNTIgnitionFlintAndSteel, rng); ok {
		t.Fatal("PrimeTNTAt must reject y=-1 in Nether")
	}
	if ok, _ := nether.PrimeTNTAt(14, 256, 14, TNTIgnitionFlintAndSteel, rng); ok {
		t.Fatal("PrimeTNTAt must reject y=256 in Nether")
	}
	// Explosion right at y=0 with causesFire=true must not destroy or ignite y < 0 or place fire at y=0 (pos.Y <= minY).
	nether.SetBlock(20, 0, 20, StateDirt)
	nether.SetBlock(20, 1, 20, StateDirt)
	expOut := nether.SimulateExplosionRays(20.5, 0.5, 20.5, 4.0, true, true, rng)
	for _, p := range expOut.DestroyedBlocks {
		if p.Y < 0 || p.Y >= 256 {
			t.Fatalf("explosion destroyed out-of-bounds block at %v in Nether", p)
		}
	}
	for _, p := range expOut.FirePositions {
		if p.Y <= 0 || p.Y >= 256 {
			t.Fatalf("explosion placed fire at invalid Y=%d in Nether", p.Y)
		}
	}
}

func TestYBoundsDimensionLightingRespectsVerticalLimits(t *testing.T) {
	// End (0..256, HasSkylight=true): build a 1-block-high solid wall at y=0 separating
	// glowstone at (4,0,4) from (6,0,4), with a solid roof at y=1 over the chamber so
	// block light can ONLY reach (6,0,4) if it illegally leaks underneath through y=-1!
	end := newYBoundsTestCache(t, EndDimensionType)
	for z := 2; z <= 6; z++ {
		for x := 2; x <= 8; x++ {
			end.SetBlock(x, 1, z, StateStone) // solid ceiling at y=1
		}
	}
	for z := 2; z <= 6; z++ {
		end.SetBlock(5, 0, z, StateStone) // solid divider wall at x=5, y=0
		end.SetBlock(2, 0, z, StateStone) // outer west wall
		end.SetBlock(8, 0, z, StateStone) // outer east wall
	}
	for x := 2; x <= 8; x++ {
		end.SetBlock(x, 0, 2, StateStone) // outer north wall
		end.SetBlock(x, 0, 6, StateStone) // outer south wall
	}
	glowstone := mustStateID(t, "minecraft:glowstone", nil)
	if ok, _ := end.SetBlockWithLight(4, 0, 4, glowstone); !ok {
		t.Fatal("failed to place glowstone at (4,0,4) in End")
	}

	ch := end.chunkAt(0, 0)
	_, srcBlock, ready := ch.LightAt(4, 0, 4)
	if !ready || srcBlock != 15 {
		t.Fatalf("glowstone block light = (%d, ready=%v), want (15, true)", srcBlock, ready)
	}
	_, leakedBlock, _ := ch.LightAt(6, 0, 4)
	if leakedBlock != 0 {
		t.Fatalf("block light leaked underneath y=0 wall in End: got %d at (6,0,4), want 0", leakedBlock)
	}
	if skyOOB, blkOOB, _ := ch.LightAt(4, -1, 4); skyOOB != 0 || blkOOB != 0 {
		t.Fatalf("End light at y=-1 = (sky=%d, block=%d), want (0, 0)", skyOOB, blkOOB)
	}
	if skyOOB, blkOOB, _ := ch.LightAt(4, 256, 4); skyOOB != 0 || blkOOB != 0 {
		t.Fatalf("End light at y=256 = (sky=%d, block=%d), want (0, 0)", skyOOB, blkOOB)
	}

	// Same check in Nether (0..256, HasSkylight=false): no block light wrap under y=0, sky light always 0.
	nether := newYBoundsTestCache(t, NetherDimensionType)
	for z := 2; z <= 6; z++ {
		for x := 2; x <= 8; x++ {
			nether.SetBlock(x, 1, z, StateStone)
		}
		nether.SetBlock(5, 0, z, StateStone)
		nether.SetBlock(2, 0, z, StateStone)
		nether.SetBlock(8, 0, z, StateStone)
	}
	for x := 2; x <= 8; x++ {
		nether.SetBlock(x, 0, 2, StateStone)
		nether.SetBlock(x, 0, 6, StateStone)
	}
	if ok, _ := nether.SetBlockWithLight(4, 0, 4, glowstone); !ok {
		t.Fatal("failed to place glowstone at (4,0,4) in Nether")
	}
	nch := nether.chunkAt(0, 0)
	nSky, nBlk, nReady := nch.LightAt(6, 0, 4)
	if !nReady || nSky != 0 || nBlk != 0 {
		t.Fatalf("Nether light at (6,0,4) = (sky=%d, block=%d, ready=%v), want (0, 0, true)", nSky, nBlk, nReady)
	}
}
