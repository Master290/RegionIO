package server

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func newBETickPerfServer(tb testing.TB) (*Server, *world.Cache) {
	tb.Helper()
	_ = DefaultSmeltingBook()
	_ = DefaultBrewingRegistry()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	tb.Cleanup(func() {
		srv.Close()
	})
	return srv, srv.DimensionChunks(world.DimensionOverworld)
}

func setupPerfBeacons(tb testing.TB, srv *Server, cache *world.Cache, count int, stagger bool) {
	tb.Helper()
	beaconState, ok := world.BlockStateIDByProperties("minecraft:beacon", nil)
	if !ok {
		tb.Fatalf("missing minecraft:beacon state")
	}
	ironState, ok := world.BlockStateIDByProperties("minecraft:iron_block", nil)
	if !ok {
		tb.Fatalf("missing minecraft:iron_block state")
	}
	redGlass, ok := world.BlockStateIDByProperties("minecraft:red_stained_glass", nil)
	if !ok {
		tb.Fatalf("missing minecraft:red_stained_glass state")
	}
	// Space beacons 12 blocks apart so 9x9 pyramids do not collide and span multiple chunks.
	by := 70
	for i := 0; i < count; i++ {
		bx := 16 + (i%8)*12
		bz := 16 + (i/8)*12
		cache.SetBlock(bx, by, bz, beaconState)
		for layer := 1; layer <= BeaconMaxLevel; layer++ {
			py := by - layer
			for x := bx - layer; x <= bx+layer; x++ {
				for z := bz - layer; z <= bz+layer; z++ {
					cache.SetBlock(x, py, z, ironState)
				}
			}
		}
		if i%4 == 0 {
			cache.SetBlock(bx, by+2, bz, redGlass)
		}
		tickCounter := 0
		if stagger {
			tickCounter = (i * BeaconTickInterval) / count
		}
		srv.SetBeaconState(BeaconBlockEntity{
			ID:              "minecraft:beacon",
			Dimension:       world.DimensionOverworld,
			X:               bx,
			Y:               by,
			Z:               bz,
			Levels:          BeaconMaxLevel,
			PrimaryEffect:   EffectSpeed,
			SecondaryEffect: EffectRegeneration,
			TickCounter:     tickCounter,
		})
		_, _ = srv.UpdateBeaconAt(bx, by, bz, nil)
		// Restore staggered counter after UpdateBeaconAt.
		bs := srv.beaconState()
		bs.mu.Lock()
		if b := bs.beacons[beaconKey{dim: world.DimensionOverworld, x: bx, y: by, z: bz}]; b != nil {
			b.TickCounter = tickCounter
		}
		bs.mu.Unlock()
	}
}

func BenchmarkTickBeacons(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newBETickPerfServer(b)
			setupPerfBeacons(b, srv, cache, count, true)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickBeacons()
			}
		})
	}
}

func BenchmarkTickBeaconsWithPlayers(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newBETickPerfServer(b)
			setupPerfBeacons(b, srv, cache, count, true)
			for p := 0; p < 4; p++ {
				name := fmt.Sprintf("BeaconPlayer%d", p)
				sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
					return nil
				})
				if err != nil {
					b.Fatalf("RegisterPlayer: %v", err)
				}
				srv.SetPlayerTransform(sess, float64(16+(p%4)*12), 71.0, float64(16+(p/4)*12), 0, 0, true)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickBeacons()
			}
		})
	}
}

func BenchmarkBeaconPyramidAndSkyCheck(b *testing.B) {
	srv, cache := newBETickPerfServer(b)
	setupPerfBeacons(b, srv, cache, 1, false)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = CheckBeaconPyramidLevel(cache.GetBlock, 16, 70, 16)
		_, _ = CheckBeaconSkyAndBeam(cache.GetBlock, 16, 70, 16, BeaconDefaultMaxBuild)
	}
}

func BenchmarkTickBrewingStandsIdle(b *testing.B) {
	for _, count := range []int{64} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newBETickPerfServer(b)
			st := BrewingStandBlockState(true, true, true)
			waterBottle := world.NewNamedItemStack("minecraft:potion", 1)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				cache.SetBlock(x, 65, z, st)
				srv.SetBrewingStandState(BrewingStandBlockEntity{
					ID:          "minecraft:brewing_stand",
					Dimension:   world.DimensionOverworld,
					X:           x,
					Y:           65,
					Z:           z,
					Items:       [BrewingStandSlotCount]world.ItemStack{waterBottle, waterBottle, waterBottle, {}, {}},
					PotionTypes: [3]string{PotionWater, PotionWater, PotionWater},
					Fuel:        20,
				})
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickBrewingStands()
			}
		})
	}
}

func BenchmarkTickBrewingStandsActive(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newBETickPerfServer(b)
			st := BrewingStandBlockState(true, true, true)
			waterBottle := world.NewNamedItemStack("minecraft:potion", 1)
			netherWart := world.NewNamedItemStack("minecraft:nether_wart", 64)
			blazePowder := world.NewNamedItemStack("minecraft:blaze_powder", 64)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				cache.SetBlock(x, 65, z, st)
				srv.SetBrewingStandState(BrewingStandBlockEntity{
					ID:          "minecraft:brewing_stand",
					Dimension:   world.DimensionOverworld,
					X:           x,
					Y:           65,
					Z:           z,
					Items:       [BrewingStandSlotCount]world.ItemStack{waterBottle, waterBottle, waterBottle, netherWart, blazePowder},
					PotionTypes: [3]string{PotionWater, PotionWater, PotionWater},
					Fuel:        20,
				})
			}
			// Start all stands brewing.
			srv.TickBrewingStands()

			bs := srv.brewingState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i&255 == 255 {
					bs.mu.Lock()
					for _, stand := range bs.stands {
						if stand == nil {
							continue
						}
						stand.Items[0] = waterBottle
						stand.Items[1] = waterBottle
						stand.Items[2] = waterBottle
						stand.PotionTypes = [3]string{PotionWater, PotionWater, PotionWater}
						stand.Items[BrewingStandSlotIngredient] = netherWart
						stand.Items[BrewingStandSlotFuel] = blazePowder
						stand.ingredient = "minecraft:nether_wart"
						stand.BrewTime = DefaultBrewingTime
						stand.Fuel = 20
					}
					bs.mu.Unlock()
				}
				srv.TickBrewingStands()
			}
		})
	}
}

func BenchmarkTickBrewingStandsWithViewers(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newBETickPerfServer(b)
			st := BrewingStandBlockState(true, true, true)
			waterBottle := world.NewNamedItemStack("minecraft:potion", 1)
			netherWart := world.NewNamedItemStack("minecraft:nether_wart", 64)
			blazePowder := world.NewNamedItemStack("minecraft:blaze_powder", 64)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				cache.SetBlock(x, 65, z, st)
				srv.SetBrewingStandState(BrewingStandBlockEntity{
					ID:          "minecraft:brewing_stand",
					Dimension:   world.DimensionOverworld,
					X:           x,
					Y:           65,
					Z:           z,
					Items:       [BrewingStandSlotCount]world.ItemStack{waterBottle, waterBottle, waterBottle, netherWart, blazePowder},
					PotionTypes: [3]string{PotionWater, PotionWater, PotionWater},
					Fuel:        20,
				})
			}
			var viewer *PlayerSession
			for p := 0; p < 4; p++ {
				name := fmt.Sprintf("BrewViewer%d", p)
				sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
					return nil
				})
				if err != nil {
					b.Fatalf("RegisterPlayer: %v", err)
				}
				if p == 0 {
					viewer = sess
				}
			}
			if _, err := srv.OpenBrewingStand(viewer, 10, 65, 10); err != nil {
				b.Fatalf("OpenBrewingStand: %v", err)
			}
			srv.TickBrewingStands()

			bs := srv.brewingState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i&255 == 255 {
					bs.mu.Lock()
					for _, stand := range bs.stands {
						if stand == nil {
							continue
						}
						stand.Items[0] = waterBottle
						stand.Items[1] = waterBottle
						stand.Items[2] = waterBottle
						stand.PotionTypes = [3]string{PotionWater, PotionWater, PotionWater}
						stand.Items[BrewingStandSlotIngredient] = netherWart
						stand.Items[BrewingStandSlotFuel] = blazePowder
						stand.ingredient = "minecraft:nether_wart"
						stand.BrewTime = DefaultBrewingTime
						stand.Fuel = 20
					}
					bs.mu.Unlock()
				}
				srv.TickBrewingStands()
			}
		})
	}
}

func BenchmarkBrewingRecipeMix(b *testing.B) {
	reg := DefaultBrewingRegistry()
	potion := world.NewNamedItemStack("minecraft:potion", 1)
	splash := world.NewNamedItemStack("minecraft:splash_potion", 1)
	wart := world.NewNamedItemStack("minecraft:nether_wart", 1)
	sugar := world.NewNamedItemStack("minecraft:sugar", 1)
	redstone := world.NewNamedItemStack("minecraft:redstone", 1)
	gunpowder := world.NewNamedItemStack("minecraft:gunpowder", 1)
	breath := world.NewNamedItemStack("minecraft:dragon_breath", 1)
	dirt := world.NewNamedItemStack("minecraft:dirt", 1)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _ = reg.Mix(potion, PotionWater, wart)
		_, _, _ = reg.Mix(potion, PotionAwkward, sugar)
		_, _, _ = reg.Mix(potion, PotionSwiftness, redstone)
		_, _, _ = reg.Mix(potion, PotionSwiftness, gunpowder)
		_, _, _ = reg.Mix(splash, PotionSwiftness, breath)
		_, _, _ = reg.Mix(potion, PotionAwkward, dirt)
	}
}

func campfireStateForPerf(tb testing.TB, blockName string, lit, signalFire, waterlogged bool) uint16 {
	tb.Helper()
	boolStr := func(v bool) string {
		if v {
			return "true"
		}
		return "false"
	}
	st, ok := world.BlockStateIDByProperties(blockName, map[string]string{
		"facing":      "north",
		"lit":         boolStr(lit),
		"signal_fire": boolStr(signalFire),
		"waterlogged": boolStr(waterlogged),
	})
	if !ok {
		tb.Fatalf("BlockStateIDByProperties(%q) failed", blockName)
	}
	return st
}

func BenchmarkTickCampfiresIdle(b *testing.B) {
	for _, count := range []int{64} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newBETickPerfServer(b)
			regularLit := campfireStateForPerf(b, "minecraft:campfire", true, false, false)
			soulLit := campfireStateForPerf(b, "minecraft:soul_campfire", true, false, false)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				st := regularLit
				id := "minecraft:campfire"
				if i%2 == 1 {
					st = soulLit
					id = "minecraft:soul_campfire"
				}
				cache.SetBlock(x, 65, z, st)
				srv.SetCampfireState(CampfireBlockEntity{
					ID:        id,
					Dimension: world.DimensionOverworld,
					X:         x,
					Y:         65,
					Z:         z,
				})
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickCampfires()
			}
		})
	}
}

func BenchmarkTickCampfiresCooking(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newBETickPerfServer(b)
			regularLit := campfireStateForPerf(b, "minecraft:campfire", true, false, false)
			soulLit := campfireStateForPerf(b, "minecraft:soul_campfire", true, true, false)
			foods := [CampfireSlotCount]world.ItemStack{
				world.NewNamedItemStack("minecraft:beef", 1),
				world.NewNamedItemStack("minecraft:porkchop", 1),
				world.NewNamedItemStack("minecraft:chicken", 1),
				world.NewNamedItemStack("minecraft:potato", 1),
			}
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				st := regularLit
				id := "minecraft:campfire"
				if i%2 == 1 {
					st = soulLit
					id = "minecraft:soul_campfire"
				}
				cache.SetBlock(x, 65, z, st)
				srv.SetCampfireState(CampfireBlockEntity{
					ID:              id,
					Dimension:       world.DimensionOverworld,
					X:               x,
					Y:               65,
					Z:               z,
					Items:           foods,
					CookingProgress: [CampfireSlotCount]int16{0, 10, 20, 30},
					CookingTime:     [CampfireSlotCount]int16{600, 600, 600, 600},
				})
			}
			cs := srv.campfireState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i&511 == 511 {
					cs.mu.Lock()
					for _, be := range cs.campfires {
						if be == nil {
							continue
						}
						be.Items = foods
						be.CookingProgress = [CampfireSlotCount]int16{0, 10, 20, 30}
						be.CookingTime = [CampfireSlotCount]int16{600, 600, 600, 600}
					}
					cs.mu.Unlock()
				}
				srv.TickCampfires()
			}
		})
	}
}

func TestBeaconLookupTableParity(t *testing.T) {
	initBeaconLookupTables()
	beaconCount := 0
	baseCount := 0
	stainedCount := 0
	for id := 0; id < 65536; id++ {
		st := uint16(id)
		name := world.BlockName(st)

		wantBeacon := name == "minecraft:beacon"
		if got := IsBeaconBlock(st); got != wantBeacon {
			t.Fatalf("state %d (%q): IsBeaconBlock=%v, want %v", st, name, got, wantBeacon)
		}
		if wantBeacon {
			beaconCount++
		}

		wantBase := st != world.StateAir && IsBeaconBaseBlockName(name)
		if got := IsBeaconBaseBlockState(st); got != wantBase {
			t.Fatalf("state %d (%q): IsBeaconBaseBlockState=%v, want %v", st, name, got, wantBase)
		}
		if wantBase {
			baseCount++
		}

		wantPassable := st == world.StateAir || IsBeaconBeamPassableBlockName(name)
		if got := IsBeaconBeamPassableBlockState(st); got != wantPassable {
			t.Fatalf("state %d (%q): IsBeaconBeamPassableBlockState=%v, want %v", st, name, got, wantPassable)
		}

		wantCol, wantStained := StainedGlassBeamColor(name)
		colIdx := beaconBlockMetaTable[st] >> beaconMetaStainedOffset
		if (colIdx != 0) != wantStained {
			t.Fatalf("state %d (%q): stained=%v, want %v", st, name, colIdx != 0, wantStained)
		}
		if wantStained {
			stainedCount++
			if gotCol := beaconStainedColorLUT[colIdx]; gotCol != wantCol {
				t.Fatalf("state %d (%q): stained color=%v, want %v", st, name, gotCol, wantCol)
			}
		}
	}
	if beaconCount == 0 || baseCount < 5 || stainedCount < 32 {
		t.Fatalf("unexpected counts: beacon=%d base=%d stained=%d", beaconCount, baseCount, stainedCount)
	}

	// Verify cache sky/beam path matches generic CheckBeaconSkyAndBeam across stained glass + tinted glass.
	srv, cache := newBETickPerfServer(t)
	bx, by, bz := 20, 70, 20
	setupPerfBeacons(t, srv, cache, 1, false)
	redGlass, _ := world.BlockStateIDByProperties("minecraft:red_stained_glass", nil)
	blueGlass, _ := world.BlockStateIDByProperties("minecraft:blue_stained_glass", nil)
	tintedGlass, _ := world.BlockStateIDByProperties("minecraft:tinted_glass", nil)

	cache.SetBlock(bx, by+1, bz, redGlass)
	cache.SetBlock(bx, by+5, bz, blueGlass)
	clear1, sec1 := CheckBeaconSkyAndBeam(cache.GetBlock, bx, by, bz, BeaconDefaultMaxBuild)
	clear2, sec2 := checkBeaconSkyAndBeamCache(cache, bx, by, bz, BeaconDefaultMaxBuild, nil)
	if clear1 != clear2 || !equalBeaconBeamSections(sec1, sec2) {
		t.Fatalf("sky/beam mismatch: generic=(%v,%+v) cache=(%v,%+v)", clear1, sec1, clear2, sec2)
	}
	cache.SetBlock(bx, by+10, bz, tintedGlass)
	clear1, sec1 = CheckBeaconSkyAndBeam(cache.GetBlock, bx, by, bz, BeaconDefaultMaxBuild)
	clear2, sec2 = checkBeaconSkyAndBeamCache(cache, bx, by, bz, BeaconDefaultMaxBuild, nil)
	if clear1 || clear2 || sec1 != nil || sec2 != nil {
		t.Fatalf("tinted glass should block beam: generic=(%v,%+v) cache=(%v,%+v)", clear1, sec1, clear2, sec2)
	}
}

func TestBrewingRegistryLookupParity(t *testing.T) {
	reg := DefaultBrewingRegistry()
	potionMixes := reg.PotionMixes()
	containerMixes := reg.ContainerMixes()

	bottles := []string{"minecraft:potion", "minecraft:splash_potion", "minecraft:lingering_potion", "minecraft:glass_bottle", "minecraft:dirt"}
	potions := []string{
		"", PotionWater, PotionMundane, PotionThick, PotionAwkward,
		PotionNightVision, PotionLongNightVision, PotionInvisibility,
		PotionSwiftness, PotionLongSwiftness, PotionStrongSwiftness,
		PotionHealing, PotionStrongHealing, PotionPoison, PotionLongPoison, PotionStrongPoison,
		PotionWindCharged, PotionWeaving, PotionOozing, PotionInfested,
	}
	reagents := []string{
		"minecraft:nether_wart", "minecraft:redstone", "minecraft:glowstone_dust",
		"minecraft:fermented_spider_eye", "minecraft:gunpowder", "minecraft:dragon_breath",
		"minecraft:sugar", "minecraft:golden_carrot", "minecraft:breeze_rod",
		"minecraft:blaze_powder", "minecraft:dirt",
	}

	refMix := func(bottleStack world.ItemStack, potionType string, ing world.ItemStack) (string, string, bool) {
		if bottleStack.IsEmpty() || ing.IsEmpty() || !IsPotionItem(bottleStack) {
			return "", "", false
		}
		inItem := normalizeBrewingItem(bottleStack.ResolvedID())
		reag := normalizeBrewingItem(ing.ResolvedID())
		inPot := canonicalPotionID(potionType)
		for _, pm := range potionMixes {
			if pm.From == inPot && pm.Reagent == reag {
				return inItem, pm.To, true
			}
		}
		for _, cm := range containerMixes {
			if cm.From == inItem && cm.Reagent == reag {
				return cm.To, inPot, true
			}
		}
		return "", "", false
	}

	for _, bName := range bottles {
		bStack := world.NewNamedItemStack(bName, 1)
		bNameOnly := world.ItemStack{ID: bName, Count: 1}
		for _, pType := range potions {
			for _, rName := range reagents {
				rStack := world.NewNamedItemStack(rName, 1)
				rNameOnly := world.ItemStack{ID: rName, Count: 1}

				wantItem, wantPot, wantOK := refMix(bStack, pType, rStack)

				gotStack, gotPot, gotOK := reg.Mix(bStack, pType, rStack)
				if gotOK != wantOK || (wantOK && (gotStack.ResolvedID() != wantItem || gotPot != wantPot)) {
					t.Fatalf("Mix(%s,%s,%s) = (%s,%s,%v), want (%s,%s,%v)",
						bName, pType, rName, gotStack.ResolvedID(), gotPot, gotOK, wantItem, wantPot, wantOK)
				}

				gotStack2, gotPot2, gotOK2 := reg.Mix(bNameOnly, pType, rNameOnly)
				if gotOK2 != wantOK || (wantOK && (gotStack2.ResolvedID() != wantItem || gotPot2 != wantPot)) {
					t.Fatalf("Mix name-only(%s,%s,%s) = (%s,%s,%v), want (%s,%s,%v)",
						bName, pType, rName, gotStack2.ResolvedID(), gotPot2, gotOK2, wantItem, wantPot, wantOK)
				}
			}
		}
	}

	// Verify case/whitespace normalization on unindexed name-only stacks.
	if !IsBrewingIngredient(world.ItemStack{ID: " NETHER_WART ", Count: 1}) {
		t.Fatal("expected uppercase unprefixed nether_wart to be a valid ingredient")
	}
	if !IsBrewingFuel(world.ItemStack{ID: " BLAZE_POWDER ", Count: 1}) {
		t.Fatal("expected uppercase unprefixed blaze_powder to be valid fuel")
	}
	if !CanPlaceInBrewingBottleSlot(world.ItemStack{ID: " GLASS_BOTTLE ", Count: 1}) {
		t.Fatal("expected uppercase unprefixed glass_bottle to be allowed in bottle slot")
	}

	// Verify batched TickBrewingStands sends ContainerSetData updates to open viewers and completes brew cleanly.
	srv, cache := newBETickPerfServer(t)
	var dataPackets atomic.Int32
	var contentPackets atomic.Int32
	sess, err := srv.RegisterPlayer(Profile{Name: "BrewParityViewer", UUID: OfflineUUID("BrewParityViewer")}, func(id int32, _ []byte) error {
		switch id {
		case protocol.PlayContainerSetData:
			dataPackets.Add(1)
		case protocol.PlayContainerSetContent:
			contentPackets.Add(1)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	bx, by, bz := 12, 65, 12
	cache.SetBlock(bx, by, bz, BrewingStandBlockState(false, false, false))
	if _, err := srv.OpenBrewingStand(sess, bx, by, bz); err != nil {
		t.Fatalf("OpenBrewingStand: %v", err)
	}
	srv.SetBrewingSlot(bx, by, bz, BrewingStandSlotBottle0, world.NewNamedItemStack("minecraft:potion", 1), PotionWater)
	srv.SetBrewingSlot(bx, by, bz, BrewingStandSlotIngredient, world.NewNamedItemStack("minecraft:nether_wart", 1), "")
	srv.SetBrewingSlot(bx, by, bz, BrewingStandSlotFuel, world.NewNamedItemStack("minecraft:blaze_powder", 1), "")

	dataPackets.Store(0)
	contentPackets.Store(0)
	// Tick 1: fuel refill + brew start (slotsChanged=true -> content packet)
	if changed := srv.TickBrewingStands(); changed != 1 {
		t.Fatalf("start tick changed=%d, want 1", changed)
	}
	if contentPackets.Load() < 1 {
		t.Fatal("expected PlayContainerSetContent packet on fuel refill")
	}
	// Tick 2..400: intermediate ticks send PlayContainerSetData
	for i := 0; i < int(DefaultBrewingTime)-1; i++ {
		srv.TickBrewingStands()
	}
	if dataPackets.Load() < 2*399 {
		t.Fatalf("expected at least %d ContainerSetData packets during brew, got %d", 2*399, dataPackets.Load())
	}
	// Final tick completes brewing.
	srv.TickBrewingStands()
	stand, ok := srv.BrewingStandAt(bx, by, bz)
	if !ok || stand.BrewTime != 0 || stand.PotionTypes[0] != PotionAwkward || !stand.Items[BrewingStandSlotIngredient].IsEmpty() {
		t.Fatalf("unexpected stand after completion: %+v (ok=%v)", stand, ok)
	}
}

func TestCampfireLookupTableParity(t *testing.T) {
	initCampfireLookupTables()
	campfireCount := 0
	soulCount := 0
	for id := 0; id < 65536; id++ {
		st := uint16(id)
		name := world.BlockName(st)
		wantCamp := name == "minecraft:campfire" || name == "minecraft:soul_campfire"
		wantSoul := name == "minecraft:soul_campfire"
		if got := IsCampfireBlock(st); got != wantCamp {
			t.Fatalf("state %d (%q): IsCampfireBlock=%v, want %v", st, name, got, wantCamp)
		}
		if got := IsSoulCampfireBlock(st); got != wantSoul {
			t.Fatalf("state %d (%q): IsSoulCampfireBlock=%v, want %v", st, name, got, wantSoul)
		}
		var wantLit, wantSignal, wantWater bool
		if wantCamp {
			campfireCount++
			if wantSoul {
				soulCount++
			}
			props := world.BlockProperties(st)
			wantLit = props["lit"] == "true"
			wantSignal = props["signal_fire"] == "true"
			wantWater = props["waterlogged"] == "true"
		}
		if got := CampfireStateLit(st); got != wantLit {
			t.Fatalf("state %d (%q): CampfireStateLit=%v, want %v", st, name, got, wantLit)
		}
		if got := CampfireStateSignalFire(st); got != wantSignal {
			t.Fatalf("state %d (%q): CampfireStateSignalFire=%v, want %v", st, name, got, wantSignal)
		}
		if got := CampfireStateWaterlogged(st); got != wantWater {
			t.Fatalf("state %d (%q): CampfireStateWaterlogged=%v, want %v", st, name, got, wantWater)
		}
		dmg, dmgOK := CampfireContactDamageForState(st)
		wantDmgOK := wantCamp && wantLit && !wantWater
		wantDmg := float32(0)
		if wantDmgOK {
			if wantSoul {
				wantDmg = CampfireSoulDamage
			} else {
				wantDmg = CampfireRegularDamage
			}
		}
		if dmgOK != wantDmgOK || dmg != wantDmg {
			t.Fatalf("state %d (%q): CampfireContactDamageForState=(%v,%v), want (%v,%v)", st, name, dmg, dmgOK, wantDmg, wantDmgOK)
		}
	}
	if campfireCount == 0 || soulCount == 0 {
		t.Fatalf("expected campfire states, got total=%d soul=%d", campfireCount, soulCount)
	}

	// Verify batched TickCampfires handles cooking completion, unlit cooldown decay, waterlogged douse, and block break.
	srv, cache := newBETickPerfServer(t)
	dim := world.DimensionOverworld
	campLit := campfireStateForPerf(t, "minecraft:campfire", true, false, false)
	campUnlit := campfireStateForPerf(t, "minecraft:campfire", false, false, false)
	campWater := campfireStateForPerf(t, "minecraft:campfire", false, false, true)

	// 1) Cooking completion at (10, 65, 10)
	cache.SetBlock(10, 65, 10, campLit)
	if _, ok := srv.PlaceFoodOnCampfire(dim, 10, 65, 10, world.NewNamedItemStack("minecraft:beef", 1)); !ok {
		t.Fatal("PlaceFoodOnCampfire failed")
	}
	// 2) Unlit cooldown decay at (14, 65, 10)
	cache.SetBlock(14, 65, 10, campUnlit)
	srv.SetCampfireState(CampfireBlockEntity{
		ID:              "minecraft:campfire",
		Dimension:       dim,
		X:               14,
		Y:               65,
		Z:               10,
		Items:           [CampfireSlotCount]world.ItemStack{world.NewNamedItemStack("minecraft:porkchop", 1)},
		CookingProgress: [CampfireSlotCount]int16{10},
		CookingTime:     [CampfireSlotCount]int16{600},
	})
	// 3) Waterlogged douse at (18, 65, 10)
	cache.SetBlock(18, 65, 10, campWater)
	srv.SetCampfireState(CampfireBlockEntity{
		ID:        "minecraft:campfire",
		Dimension: dim,
		X:         18,
		Y:         65,
		Z:         10,
		Items:     [CampfireSlotCount]world.ItemStack{world.NewNamedItemStack("minecraft:chicken", 1)},
	})
	// 4) Broken campfire block at (22, 65, 10)
	cache.SetBlock(22, 65, 10, campLit)
	if _, ok := srv.PlaceFoodOnCampfire(dim, 22, 65, 10, world.NewNamedItemStack("minecraft:potato", 1)); !ok {
		t.Fatal("PlaceFoodOnCampfire for break test failed")
	}
	cache.SetBlock(22, 65, 10, world.StateAir)

	// Tick once: waterlogged douses, unlit decays 10->8, lit advances 0->1, broken is removed.
	if changed := srv.TickCampfires(); changed != 3 {
		t.Fatalf("first TickCampfires changed=%d, want 3", changed)
	}
	if be, ok := srv.CampfireAt(dim, 14, 65, 10); !ok || be.CookingProgress[0] != 8 {
		t.Fatalf("unlit cooldown progress = %d (ok=%v), want 8", be.CookingProgress[0], ok)
	}
	if be, ok := srv.CampfireAt(dim, 18, 65, 10); !ok || !be.Items[0].IsEmpty() {
		t.Fatalf("waterlogged campfire should have doused items: %+v", be.Items[0])
	}
	if _, ok := srv.CampfireAt(dim, 22, 65, 10); ok {
		t.Fatal("broken campfire block entity should have been removed")
	}

	// Remaining 599 ticks complete cooking at (10, 65, 10).
	for i := 0; i < int(CampfireDefaultCookTime)-1; i++ {
		srv.TickCampfires()
	}
	if be, ok := srv.CampfireAt(dim, 10, 65, 10); !ok || !be.Items[0].IsEmpty() {
		t.Fatalf("expected campfire at (10,65,10) to finish cooking, got %+v", be.Items[0])
	}
}

func TestBeaconBrewCampfireConcurrentRace(t *testing.T) {
	srv, cache := newBETickPerfServer(t)

	// Setup 4 beacons, 4 brewing stands, 4 campfires, and 2 players.
	setupPerfBeacons(t, srv, cache, 4, true)

	brewState := BrewingStandBlockState(true, false, false)
	waterBottle := world.NewNamedItemStack("minecraft:potion", 1)
	netherWart := world.NewNamedItemStack("minecraft:nether_wart", 64)
	blazePowder := world.NewNamedItemStack("minecraft:blaze_powder", 64)
	for i := 0; i < 4; i++ {
		x := 60 + i*3
		cache.SetBlock(x, 65, 10, brewState)
		srv.SetBrewingStandState(BrewingStandBlockEntity{
			ID:          "minecraft:brewing_stand",
			Dimension:   world.DimensionOverworld,
			X:           x,
			Y:           65,
			Z:           10,
			Items:       [BrewingStandSlotCount]world.ItemStack{waterBottle, {}, {}, netherWart, blazePowder},
			PotionTypes: [3]string{PotionWater},
			Fuel:        20,
		})
	}

	campLit := campfireStateForPerf(t, "minecraft:campfire", true, false, false)
	campUnlit := campfireStateForPerf(t, "minecraft:campfire", false, false, false)
	for i := 0; i < 4; i++ {
		x := 80 + i*3
		cache.SetBlock(x, 65, 10, campLit)
		srv.PlaceFoodOnCampfire(world.DimensionOverworld, x, 65, 10, world.NewNamedItemStack("minecraft:beef", 1))
	}

	p1, err := srv.RegisterPlayer(Profile{Name: "RacePlayer1", UUID: OfflineUUID("RacePlayer1")}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer p1: %v", err)
	}
	p2, err := srv.RegisterPlayer(Profile{Name: "RacePlayer2", UUID: OfflineUUID("RacePlayer2")}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer p2: %v", err)
	}
	srv.SetPlayerTransform(p1, 16, 71, 16, 0, 0, true)
	srv.SetPlayerTransform(p2, 60, 65, 10, 0, 0, true)
	brewCID, err := srv.OpenBrewingStand(p2, 60, 65, 10)
	if err != nil {
		t.Fatalf("OpenBrewingStand: %v", err)
	}
	beaconCID, err := srv.OpenBeacon(p1, 16, 70, 16)
	if err != nil {
		t.Fatalf("OpenBeacon: %v", err)
	}

	var wg sync.WaitGroup
	// Goroutine 1: 20-TPS ticking all 3 block entity systems concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 160; i++ {
			srv.TickBeacons()
			srv.TickBrewingStands()
			srv.TickCampfires()
		}
	}()

	// Goroutine 2: concurrent beacon updates, clicks, and sky-block toggles.
	wg.Add(1)
	go func() {
		defer wg.Done()
		stone, _ := world.BlockStateIDByProperties("minecraft:stone", nil)
		for i := 0; i < 80; i++ {
			if i%2 == 0 {
				cache.SetBlock(16, 75, 16, stone)
			} else {
				cache.SetBlock(16, 75, 16, world.StateAir)
			}
			_, _ = srv.UpdateBeaconAt(16, 70, 16, p1)
			_ = srv.HandleBeaconClick(p1, ContainerClick{ContainerID: beaconCID, Slot: 0, Button: 0, Mode: ContainerInputPickup})
		}
	}()

	// Goroutine 3: concurrent brewing slot mutations and container clicks.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			srv.SetBrewingSlot(63, 65, 10, BrewingStandSlotBottle1, waterBottle, PotionWater)
			_ = srv.HandleBrewingStandClick(p2, ContainerClick{ContainerID: brewCID, Slot: 0, Button: 0, Mode: ContainerInputPickup})
			_, _ = srv.BrewingStandAt(60, 65, 10)
		}
	}()

	// Goroutine 4: concurrent campfire food placement, extinguish/relight, and block swaps.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			if i%2 == 0 {
				cache.SetBlock(80, 65, 10, campUnlit)
			} else {
				cache.SetBlock(80, 65, 10, campLit)
			}
			srv.PlaceFoodOnCampfire(world.DimensionOverworld, 83, 65, 10, world.NewNamedItemStack("minecraft:porkchop", 1))
			_, _ = srv.CampfireAt(world.DimensionOverworld, 80, 65, 10)
		}
	}()

	wg.Wait()
}
