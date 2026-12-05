package world

import (
	"math/rand"
	"testing"
)

func TestVanillaBlastResistances2612(t *testing.T) {
	cases := []struct {
		name string
		want float64
	}{
		{"minecraft:trial_spawner", 50.0},
		{"minecraft:vault", 50.0},
		{"minecraft:heavy_core", 30.0},
	}
	for _, tc := range cases {
		st, ok := BlockStateByName(tc.name, nil)
		if !ok {
			t.Fatalf("missing block state %s", tc.name)
		}
		if got := BlockBlastResistance(st); got != tc.want {
			t.Fatalf("BlockBlastResistance(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Verify TNT (radius 4.0) cannot break trial_spawner, vault, or heavy_core,
	// while breaking adjacent dirt.
	c := NewCache(-1, GenerateFlat)
	trialSpawner, _ := BlockStateByName("minecraft:trial_spawner", nil)
	vault, _ := BlockStateByName("minecraft:vault", nil)
	heavyCore, _ := BlockStateByName("minecraft:heavy_core", nil)
	dirt, _ := BlockStateByName("minecraft:dirt", nil)

	c.SetBlock(10, 70, 10, StateAir)
	c.SetBlock(11, 70, 10, trialSpawner)
	c.SetBlock(9, 70, 10, vault)
	c.SetBlock(10, 70, 11, heavyCore)
	c.SetBlock(10, 70, 9, dirt)

	res := c.SimulateExplosionRays(10.5, 70.5, 10.5, TNTExplosionRadius, false, true, rand.New(rand.NewSource(1)))
	destroyed := make(map[BlockPos]bool, len(res.DestroyedBlocks))
	for _, p := range res.DestroyedBlocks {
		destroyed[p] = true
	}
	if destroyed[BlockPos{X: 11, Y: 70, Z: 10}] {
		t.Fatal("TNT explosion must not destroy trial_spawner (resistance 50)")
	}
	if destroyed[BlockPos{X: 9, Y: 70, Z: 10}] {
		t.Fatal("TNT explosion must not destroy vault (resistance 50)")
	}
	if destroyed[BlockPos{X: 10, Y: 70, Z: 11}] {
		t.Fatal("TNT explosion must not destroy heavy_core (resistance 30)")
	}
	if !destroyed[BlockPos{X: 10, Y: 70, Z: 9}] {
		t.Fatal("TNT explosion should destroy adjacent dirt")
	}
}

func TestVanillaRandomTickLavaAndPottedEyeblossom(t *testing.T) {
	c := NewCache(-1, func(cx, cz int32) *Chunk { return NewChunk(cx, cz, BiomePlains) })
	c.SetFireDimension(DimensionOverworld)
	c.SetDoFireTick(true)
	c.SetRandomTickSeed(42)

	lavaSt, ok := BlockStateByName("minecraft:lava", map[string]string{"level": "0"})
	if !ok {
		t.Fatal("missing minecraft:lava")
	}
	if !IsRandomTickableBlock(lavaSt) {
		t.Fatal("expected minecraft:lava to be random-tickable")
	}
	planks, _ := BlockStateByName("minecraft:oak_planks", nil)

	// Surround a lava block with flammable oak planks and air above so lava random ticks ignite fire.
	c.SetBlock(20, 70, 20, lavaSt)
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			if dx == 0 && dz == 0 {
				continue
			}
			c.SetBlock(20+dx, 70, 20+dz, planks)
			c.SetBlock(20+dx, 71, 20+dz, StateAir)
		}
	}
	c.SetBlock(20, 71, 20, StateAir)

	// With doFireTick=false, lava must not ignite fire.
	c.SetDoFireTick(false)
	c.SetRandomTickSpeed(400)
	for i := 0; i < 20; i++ {
		c.RandomTickLoadedChunks()
	}
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			if BlockName(c.GetBlock(20+dx, 71, 20+dz)) == "minecraft:fire" {
				t.Fatal("lava ignited fire while doFireTick=false")
			}
		}
	}

	// With doFireTick=true, lava random ticks should ignite fire.
	c.SetDoFireTick(true)
	ignited := false
	for i := 0; i < 60 && !ignited; i++ {
		c.RandomTickLoadedChunks()
		for dx := -1; dx <= 1; dx++ {
			for dz := -1; dz <= 1; dz++ {
				if BlockName(c.GetBlock(20+dx, 71, 20+dz)) == "minecraft:fire" {
					ignited = true
					break
				}
			}
		}
	}
	if !ignited {
		t.Fatal("expected lava RandomTickLoadedChunks to ignite adjacent oak planks when doFireTick=true")
	}

	// Potted eyeblossom opens at night and closes during the day via RandomTickLoadedChunks.
	pottedClosed, ok1 := BlockStateByName("minecraft:potted_closed_eyeblossom", nil)
	pottedOpen, ok2 := BlockStateByName("minecraft:potted_open_eyeblossom", nil)
	if !ok1 || !ok2 {
		t.Fatal("missing potted eyeblossom states")
	}
	if !IsEyeblossomBlock(pottedClosed) || !IsEyeblossomBlock(pottedOpen) {
		t.Fatal("expected IsEyeblossomBlock to remain true for potted eyeblossom variants")
	}
	c.SetBlock(25, 70, 25, pottedClosed)
	c.SetDayTimeIsNight(true)
	c.SetRandomTickSpeed(500)
	for i := 0; i < 40 && c.GetBlock(25, 70, 25) != pottedOpen; i++ {
		c.RandomTickLoadedChunks()
	}
	if got := BlockName(c.GetBlock(25, 70, 25)); got != "minecraft:potted_open_eyeblossom" {
		t.Fatalf("expected potted_closed_eyeblossom to open at night, got %s", got)
	}

	c.SetDayTimeIsNight(false)
	for i := 0; i < 40 && c.GetBlock(25, 70, 25) != pottedClosed; i++ {
		c.RandomTickLoadedChunks()
	}
	if got := BlockName(c.GetBlock(25, 70, 25)); got != "minecraft:potted_closed_eyeblossom" {
		t.Fatalf("expected potted_open_eyeblossom to close during day, got %s", got)
	}

	// Non-natural dimension (Nether) must NOT flip potted eyeblossom.
	c.SetFireDimension(DimensionNether)
	c.SetDayTimeIsNight(true)
	for i := 0; i < 20; i++ {
		c.RandomTickLoadedChunks()
	}
	if got := BlockName(c.GetBlock(25, 70, 25)); got != "minecraft:potted_closed_eyeblossom" {
		t.Fatalf("expected Nether potted eyeblossom to stay closed, got %s", got)
	}
}

func TestVanillaRandomTickTurtleEggDayTimeAndHatchedDrain(t *testing.T) {
	c := NewCache(-1, func(cx, cz int32) *Chunk { return NewChunk(cx, cz, BiomePlains) })
	c.SetRandomTickSeed(7)
	sand, _ := BlockStateByName("minecraft:sand", nil)
	eggHatch2 := TurtleEggState(3, 2)
	if eggHatch2 == StateAir {
		t.Fatal("missing minecraft:turtle_egg[eggs=3,hatch=2]")
	}

	c.SetBlock(12, 69, 12, sand)
	c.SetBlock(12, 70, 12, eggHatch2)

	// Set real dayTime to pre-dawn window (21600..22550 -> guaranteed crack/hatch on random tick).
	c.SetDayTime(21700)
	if c.DayTime() != 21700 {
		t.Fatalf("Cache.DayTime() = %d, want 21700", c.DayTime())
	}

	c.SetRandomTickSpeed(500)
	var hatched []HatchedTurtleEgg
	for i := 0; i < 50 && len(hatched) == 0; i++ {
		c.RandomTickLoadedChunks()
		hatched = append(hatched, c.DrainHatchedTurtleEggs()...)
	}
	if len(hatched) != 1 {
		t.Fatalf("expected 1 hatched turtle egg record, got %+v", hatched)
	}
	if hatched[0].Pos != (BlockPos{X: 12, Y: 70, Z: 12}) || hatched[0].Babies != 3 {
		t.Fatalf("hatched = %+v, want Pos=(12,70,12) Babies=3", hatched[0])
	}
	if c.GetBlock(12, 70, 12) != StateAir {
		t.Fatalf("expected hatched turtle egg block to become air, got %s", BlockName(c.GetBlock(12, 70, 12)))
	}
	if rem := c.DrainHatchedTurtleEggs(); len(rem) != 0 {
		t.Fatalf("expected second DrainHatchedTurtleEggs to be empty, got %+v", rem)
	}

	// Verify daytime (6000) does NOT always crack immediately (unlike old hardcoded 21700).
	c.SetDayTime(6000)
	c.SetBlock(14, 69, 14, sand)
	c.SetBlock(14, 70, 14, TurtleEggState(2, 0))
	rng := rand.New(rand.NewSource(12345))
	c.RandomTickBlockWithRNG(14, 70, 14, rng)
	if _, h, ok := TurtleEggCountAndHatch(c.GetBlock(14, 70, 14)); !ok || h != 0 {
		t.Fatalf("expected turtle egg at dayTime=6000 not to auto-crack like hardcoded 21700, hatch=%d ok=%v", h, ok)
	}
}

func TestVanillaUpdateLoadedDaylightDetectors(t *testing.T) {
	c := NewCache(-1, GenerateFlat)
	c.SetDimensionType(OverworldDimensionType)

	detNormal, ok := BlockStateIDByProperties("minecraft:daylight_detector", map[string]string{
		"inverted": "false",
		"power":    "0",
	})
	if !ok {
		t.Fatal("missing normal daylight_detector state")
	}
	detInv, ok := BlockStateIDByProperties("minecraft:daylight_detector", map[string]string{
		"inverted": "true",
		"power":    "0",
	})
	if !ok {
		t.Fatal("missing inverted daylight_detector state")
	}

	c.SetBlock(5, 70, 5, detNormal)
	c.SetBlock(7, 70, 5, detInv)

	// Noon, clear sky -> normal power=15, inverted power=0.
	resNoon := c.UpdateLoadedDaylightDetectors(6000, false, false)
	if len(resNoon.Changes) == 0 {
		t.Fatal("expected noon UpdateLoadedDaylightDetectors to produce block changes")
	}
	if got := BlockProperties(c.GetBlock(5, 70, 5))["power"]; got != "15" {
		t.Fatalf("normal daylight_detector noon power = %s, want 15", got)
	}
	if got := BlockProperties(c.GetBlock(7, 70, 5))["power"]; got != "0" {
		t.Fatalf("inverted daylight_detector noon power = %s, want 0", got)
	}

	// Midnight, clear sky -> normal power=0, inverted power=11.
	resNight := c.UpdateLoadedDaylightDetectors(18000, false, false)
	if len(resNight.Changes) == 0 {
		t.Fatal("expected midnight UpdateLoadedDaylightDetectors to produce block changes")
	}
	if got := BlockProperties(c.GetBlock(5, 70, 5))["power"]; got != "0" {
		t.Fatalf("normal daylight_detector midnight power = %s, want 0", got)
	}
	if got := BlockProperties(c.GetBlock(7, 70, 5))["power"]; got == "0" {
		t.Fatalf("expected inverted daylight_detector midnight power > 0, got %s", got)
	}
}
