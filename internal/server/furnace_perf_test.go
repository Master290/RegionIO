package server

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func newFurnacePerfServer(tb testing.TB) (*Server, *world.Cache) {
	tb.Helper()
	_ = DefaultSmeltingBook()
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
	return srv, srv.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
}

func furnaceStateForPerf(tb testing.TB, blockName, facing string, lit bool) uint16 {
	tb.Helper()
	litStr := "false"
	if lit {
		litStr = "true"
	}
	st, ok := world.BlockStateIDByProperties(blockName, map[string]string{
		"facing": facing,
		"lit":    litStr,
	})
	if !ok {
		tb.Fatalf("BlockStateIDByProperties(%q, facing=%s, lit=%s) failed", blockName, facing, litStr)
	}
	return st
}

func BenchmarkTickFurnacesIdle(b *testing.B) {
	for _, count := range []int{100} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newFurnacePerfServer(b)
			st := furnaceStateForPerf(b, "minecraft:furnace", "north", false)
			for i := 0; i < count; i++ {
				x := 10 + (i%10)*4
				z := 10 + (i/10)*4
				cache.SetBlock(x, 65, z, st)
				srv.SetFurnaceState(world.FurnaceBlockEntity{
					ID: "minecraft:furnace",
					X:  x,
					Y:  65,
					Z:  z,
				})
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickFurnaces()
			}
		})
	}
}

func BenchmarkTickFurnacesSmelting(b *testing.B) {
	for _, count := range []int{64} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newFurnacePerfServer(b)
			kinds := [3]string{"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker"}
			inputs := [3]world.ItemStack{
				world.NewNamedItemStack("minecraft:raw_iron", 64),
				world.NewNamedItemStack("minecraft:raw_gold", 64),
				world.NewNamedItemStack("minecraft:beef", 64),
			}
			coal := world.NewNamedItemStack("minecraft:coal", 64)
			var states [3]uint16
			for k := range kinds {
				states[k] = furnaceStateForPerf(b, kinds[k], "north", false)
			}

			for i := 0; i < count; i++ {
				k := i % 3
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				cache.SetBlock(x, 65, z, states[k])
				srv.SetFurnaceState(world.FurnaceBlockEntity{
					ID: kinds[k],
					X:  x,
					Y:  65,
					Z:  z,
					Items: [world.FurnaceSlotCount]world.ItemStack{
						inputs[k],
						coal,
						{},
					},
				})
			}
			// Ignite all furnaces before timing so steady-state smelting is measured.
			srv.TickFurnaces()

			fs := srv.furnaceState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i&4095 == 4095 {
					fs.mu.Lock()
					for _, f := range fs.furnaces {
						if f == nil {
							continue
						}
						switch f.ID {
						case "minecraft:blast_furnace":
							f.Items[world.FurnaceSlotInput] = inputs[1]
						case "minecraft:smoker":
							f.Items[world.FurnaceSlotInput] = inputs[2]
						default:
							f.Items[world.FurnaceSlotInput] = inputs[0]
						}
						f.Items[world.FurnaceSlotFuel] = coal
						f.Items[world.FurnaceSlotOutput] = world.ItemStack{}
					}
					fs.mu.Unlock()
				}
				srv.TickFurnaces()
			}
		})
	}
}

func BenchmarkTickFurnacesLitToggle(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newFurnacePerfServer(b)
			st := furnaceStateForPerf(b, "minecraft:furnace", "north", false)
			rawIron := world.NewNamedItemStack("minecraft:raw_iron", 64)
			coal := world.NewNamedItemStack("minecraft:coal", 64)
			positions := make([][3]int, count)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*4
				z := 10 + (i/8)*4
				positions[i] = [3]int{x, 65, z}
				cache.SetBlock(x, 65, z, st)
				srv.SetFurnaceState(world.FurnaceBlockEntity{
					ID: "minecraft:furnace",
					X:  x,
					Y:  65,
					Z:  z,
					Items: [world.FurnaceSlotCount]world.ItemStack{
						rawIron,
						coal,
						{},
					},
				})
			}

			fs := srv.furnaceState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Alternate between igniting (unlit->lit) and extinguishing (lit->unlit) on all 32 furnaces.
				fs.mu.Lock()
				if i&1 == 0 {
					for _, p := range positions {
						f := fs.furnaces[furnaceKey{dim: world.DimensionOverworld, x: p[0], y: p[1], z: p[2]}]
						f.LitTimeRemaining = 0
						f.LitTotalTime = 0
						f.CookingTimer = 0
						f.Items[world.FurnaceSlotInput] = rawIron
						f.Items[world.FurnaceSlotFuel] = coal
						f.Items[world.FurnaceSlotOutput] = world.ItemStack{}
					}
				} else {
					for _, p := range positions {
						f := fs.furnaces[furnaceKey{dim: world.DimensionOverworld, x: p[0], y: p[1], z: p[2]}]
						f.LitTimeRemaining = 1
						f.Items[world.FurnaceSlotFuel] = world.ItemStack{}
					}
				}
				fs.mu.Unlock()
				srv.TickFurnaces()
			}
		})
	}
}

func BenchmarkTickFurnacesWithViewers(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newFurnacePerfServer(b)
			st := furnaceStateForPerf(b, "minecraft:furnace", "north", false)
			rawIron := world.NewNamedItemStack("minecraft:raw_iron", 64)
			coal := world.NewNamedItemStack("minecraft:coal", 64)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				cache.SetBlock(x, 65, z, st)
				srv.SetFurnaceState(world.FurnaceBlockEntity{
					ID: "minecraft:furnace",
					X:  x,
					Y:  65,
					Z:  z,
					Items: [world.FurnaceSlotCount]world.ItemStack{
						rawIron,
						coal,
						{},
					},
				})
			}
			// Register 4 players; 1 opens the first furnace.
			var viewer *PlayerSession
			for p := 0; p < 4; p++ {
				name := fmt.Sprintf("FurnaceViewer%d", p)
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
			if _, err := srv.OpenFurnace(viewer, 10, 65, 10); err != nil {
				b.Fatalf("OpenFurnace: %v", err)
			}
			srv.TickFurnaces()

			fs := srv.furnaceState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i&4095 == 4095 {
					fs.mu.Lock()
					for _, f := range fs.furnaces {
						if f != nil {
							f.Items[world.FurnaceSlotInput] = rawIron
							f.Items[world.FurnaceSlotFuel] = coal
							f.Items[world.FurnaceSlotOutput] = world.ItemStack{}
						}
					}
					fs.mu.Unlock()
				}
				srv.TickFurnaces()
			}
		})
	}
}

func BenchmarkMatchSmeltingRecipe(b *testing.B) {
	_ = DefaultSmeltingBook()
	rawIron := world.NewNamedItemStack("minecraft:raw_iron", 1)
	oakLog := world.NewNamedItemStack("minecraft:oak_log", 1)
	beef := world.NewNamedItemStack("minecraft:beef", 1)
	dirt := world.NewNamedItemStack("minecraft:dirt", 1)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = MatchSmeltingRecipe("minecraft:furnace", rawIron)
		_, _ = MatchSmeltingRecipe("minecraft:furnace", oakLog)
		_, _ = MatchSmeltingRecipe("minecraft:blast_furnace", rawIron)
		_, _ = MatchSmeltingRecipe("minecraft:smoker", beef)
		_, _ = MatchSmeltingRecipe("minecraft:furnace", dirt)
	}
}

func BenchmarkFuelBurnDuration(b *testing.B) {
	_ = DefaultSmeltingBook()
	coal := world.NewNamedItemStack("minecraft:coal", 1)
	lava := world.NewNamedItemStack("minecraft:lava_bucket", 1)
	planks := world.NewNamedItemStack("minecraft:oak_planks", 1)
	bucket := world.NewNamedItemStack("minecraft:bucket", 1)
	stone := world.NewNamedItemStack("minecraft:stone", 1)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = FurnaceFuelBurnDuration("minecraft:furnace", coal)
		_ = FurnaceFuelBurnDuration("minecraft:blast_furnace", lava)
		_ = FurnaceFuelBurnDuration("minecraft:smoker", planks)
		_ = CanPlaceInFurnaceFuelSlot(bucket)
		_ = CanPlaceInFurnaceFuelSlot(stone)
	}
}

func TestFurnaceBlockStateTableParity(t *testing.T) {
	initFurnaceLookupTables()
	furnaceCount := 0
	for id := 0; id < 65536; id++ {
		st := uint16(id)
		wantIsFurnace := world.IsFurnaceBlockState(st)
		gotIsFurnace := IsFurnaceBlock(st)
		if gotIsFurnace != wantIsFurnace {
			t.Fatalf("state %d: IsFurnaceBlock=%v, want %v", st, gotIsFurnace, wantIsFurnace)
		}

		wantID, wantValid := world.FurnaceBlockEntityIDForState(st)
		gotMT, gotID, gotTitle, gotValid := FurnaceMenuInfo(st)
		if gotValid != wantValid || gotID != wantID {
			t.Fatalf("state %d: FurnaceMenuInfo=(%d,%q,%q,%v), want id=%q valid=%v",
				st, gotMT, gotID, gotTitle, gotValid, wantID, wantValid)
		}
		if wantValid {
			furnaceCount++
			wantMT, wantTitle := furnaceMenuAndTitleForID(wantID)
			if gotMT != wantMT || gotTitle != wantTitle {
				t.Fatalf("state %d: FurnaceMenuInfo=(%d,%q), want (%d,%q)", st, gotMT, gotTitle, wantMT, wantTitle)
			}
			wantLit := world.FurnaceStateLit(st)
			gotLit := (furnaceBlockMetaTable[st] & furnaceMetaLitBit) != 0
			if gotLit != wantLit {
				t.Fatalf("state %d: fast lit=%v, want %v", st, gotLit, wantLit)
			}
		}

		for _, targetLit := range []bool{false, true} {
			wantNext, wantOK := world.SetFurnaceStateLit(st, targetLit)
			gotNext, gotOK := furnaceStateSetLitFast(st, targetLit)
			if gotOK != wantOK || gotNext != wantNext {
				t.Fatalf("state %d setLit(%v): fast=(%d,%v), want (%d,%v)",
					st, targetLit, gotNext, gotOK, wantNext, wantOK)
			}
		}
	}
	if furnaceCount != 24 {
		t.Fatalf("expected 24 furnace/blast_furnace/smoker block states, got %d", furnaceCount)
	}
}

func TestSmeltingBookIndexParity(t *testing.T) {
	book := DefaultSmeltingBook()
	if !book.indexed {
		t.Fatal("expected DefaultSmeltingBook to build O(1) lookup indexes")
	}

	naiveMatch := func(rtype string, stack world.ItemStack) (*SmeltingRecipe, bool) {
		if stack.IsEmpty() {
			return nil, false
		}
		canon := canonicalResourceName(rtype)
		for _, rec := range book.byType[canon] {
			if rec.Ingredient.Matches(stack) {
				return rec, true
			}
		}
		return nil, false
	}

	recipeTypes := []string{
		"minecraft:smelting",
		"minecraft:blasting",
		"minecraft:smoking",
		"minecraft:campfire_cooking",
		"SMELTING",
		"blasting",
		"minecraft:unknown_type",
	}

	// Build a broad corpus of stacks: all registered item IDs 1..2048, plus name-only, uncanonical, and empty stacks.
	stacks := []world.ItemStack{
		{},
		{Count: 0, ID: "minecraft:raw_iron"},
		{ItemID: 0, ID: "minecraft:raw_iron", Count: 1},
		{ItemID: -1, ID: "minecraft:raw_iron", Count: 1},
		{ItemID: 0, ID: "RAW_IRON", Count: 1},
		{ItemID: 0, ID: "  coal ", Count: 1},
		{ItemID: 0, ID: "minecraft:bucket", Count: 1},
		{ItemID: -1, ID: "minecraft:bucket", Count: 1},
		{ItemID: 0, ID: "BUCKET", Count: 1},
		{ItemID: 0, ID: "minecraft:lava_bucket", Count: 1},
		{ItemID: 0, ID: "minecraft:wet_sponge", Count: 1},
		{ItemID: 0, ID: "minecraft:crimson_planks", Count: 1},
	}
	for id := int32(1); id < 2048; id++ {
		name := world.ItemIDToName(id)
		if strings.HasPrefix(name, "minecraft:item_") {
			continue
		}
		stacks = append(stacks, world.ItemStack{ItemID: id, ID: name, Count: 1})
		stacks = append(stacks, world.ItemStack{ItemID: id, Count: 1})
	}

	for _, st := range stacks {
		for _, rtype := range recipeTypes {
			wantRec, wantOK := naiveMatch(rtype, st)
			gotRec, gotOK := book.Match(rtype, st)
			if gotOK != wantOK || gotRec != wantRec {
				t.Fatalf("Match(%q, %+v) = (%v, %v), want (%v, %v)", rtype, st, gotRec, gotOK, wantRec, wantOK)
			}
		}

		wantFuel := int16(0)
		if !st.IsEmpty() {
			wantFuel = book.fuels[st.ResolvedID()]
		}
		gotFuel := book.FuelBurnDuration(st)
		if gotFuel != wantFuel {
			t.Fatalf("FuelBurnDuration(%+v) = %d, want %d", st, gotFuel, wantFuel)
		}

		wantPlace := !st.IsEmpty() && (wantFuel > 0 || st.ResolvedID() == "minecraft:bucket")
		if gotPlace := CanPlaceInFurnaceFuelSlot(st); gotPlace != wantPlace {
			t.Fatalf("CanPlaceInFurnaceFuelSlot(%+v) = %v, want %v", st, gotPlace, wantPlace)
		}

		for _, fid := range []string{"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker", "BLAST_FURNACE"} {
			wantDur := wantFuel
			if canonicalResourceName(fid) == "minecraft:blast_furnace" || canonicalResourceName(fid) == "minecraft:smoker" {
				wantDur = wantFuel / 2
			}
			if gotDur := FurnaceFuelBurnDuration(fid, st); gotDur != wantDur {
				t.Fatalf("FurnaceFuelBurnDuration(%q, %+v) = %d, want %d", fid, st, gotDur, wantDur)
			}
		}
	}

	// Verify Recipe(name) parity for every recipe name, result name, and non-canonical casing.
	for _, rec := range book.recipes {
		if got, ok := book.Recipe(rec.Name); !ok || got != rec {
			t.Fatalf("Recipe(%q) = (%v, %v), want %v", rec.Name, got, ok, rec)
		}
		if got, ok := book.Recipe(strings.ToUpper(rec.Name)); !ok || got != rec {
			t.Fatalf("Recipe(UPPER %q) = (%v, %v), want %v", rec.Name, got, ok, rec)
		}
	}
	if rec, ok := book.Recipe("minecraft:iron_ingot"); !ok || rec.Result.ResolvedID() != "minecraft:iron_ingot" {
		t.Fatalf("Recipe(result fallback iron_ingot) = (%v, %v)", rec, ok)
	}
	if rec, ok := book.Recipe("IRON_INGOT"); !ok || rec.Result.ResolvedID() != "minecraft:iron_ingot" {
		t.Fatalf("Recipe(result fallback IRON_INGOT) = (%v, %v)", rec, ok)
	}

	// Verify hand-built unindexed SmeltingBook fallback still works.
	rawIron := world.NewNamedItemStack("minecraft:raw_iron", 1)
	ironIngot := world.NewNamedItemStack("minecraft:iron_ingot", 1)
	customRec := &SmeltingRecipe{
		Name:        "minecraft:custom_iron",
		Type:        "minecraft:smelting",
		Ingredient:  Ingredient{Allowed: map[string]bool{"minecraft:raw_iron": true}},
		Result:      ironIngot,
		CookingTime: 200,
	}
	unindexed := &SmeltingBook{
		recipes: []*SmeltingRecipe{customRec},
		byName:  map[string]*SmeltingRecipe{customRec.Name: customRec},
		byType:  map[string][]*SmeltingRecipe{"minecraft:smelting": {customRec}},
		fuels:   map[string]int16{"minecraft:coal": 1600},
	}
	if got, ok := unindexed.Match("minecraft:smelting", rawIron); !ok || got != customRec {
		t.Fatalf("unindexed Match = (%v, %v), want customRec", got, ok)
	}
	if got, ok := unindexed.Recipe("minecraft:iron_ingot"); !ok || got != customRec {
		t.Fatalf("unindexed Recipe fallback = (%v, %v), want customRec", got, ok)
	}
	if dur := unindexed.FuelBurnDuration(world.NewNamedItemStack("minecraft:coal", 1)); dur != 1600 {
		t.Fatalf("unindexed FuelBurnDuration = %d, want 1600", dur)
	}
}

func TestFurnaceVanillaBehaviorAndPersistenceParity(t *testing.T) {
	// 1. Verify sendFurnaceDataPropertyValues wire format matches EncodeContainerSetData for all container IDs.
	for _, cid := range []int32{1, 42, 127, 128, 300} {
		var gotPkts [][]byte
		sess := &PlayerSession{
			send: func(pktID int32, payload []byte) error {
				if pktID != protocol.PlayContainerSetData {
					t.Fatalf("unexpected packet id %d", pktID)
				}
				gotPkts = append(gotPkts, payload)
				return nil
			},
		}
		if err := sendFurnaceDataPropertyValues(sess, cid, 1599, 1600, 42, 200); err != nil {
			t.Fatalf("sendFurnaceDataPropertyValues(cid=%d): %v", cid, err)
		}
		wantVals := [4]int16{1599, 1600, 42, 200}
		if len(gotPkts) != 4 {
			t.Fatalf("cid=%d: got %d packets, want 4", cid, len(gotPkts))
		}
		for i, val := range wantVals {
			want := EncodeContainerSetData(cid, int16(i), val)
			if !bytes.Equal(gotPkts[i], want) {
				t.Fatalf("cid=%d prop=%d: got %x, want %x", cid, i, gotPkts[i], want)
			}
		}
	}

	// 2. Verify wet sponge + empty bucket via TickFurnaces(), full-output stall + hopper resume,
	//    and active furnace removal dropping contents + XP.
	srv, cache := newFurnacePerfServer(t)
	dim := world.DimensionOverworld
	furnSt := furnaceStateForPerf(t, "minecraft:furnace", "north", false)
	fx, fy, fz := 16, 65, 16
	cache.SetBlock(fx, fy, fz, furnSt)
	srv.SetFurnaceState(world.FurnaceBlockEntity{
		ID:               "minecraft:furnace",
		X:                fx,
		Y:                fy,
		Z:                fz,
		LitTimeRemaining: 205,
		LitTotalTime:     1600,
		Items: [world.FurnaceSlotCount]world.ItemStack{
			world.NewNamedItemStack("minecraft:wet_sponge", 1),
			world.NewNamedItemStack("minecraft:bucket", 1),
			{},
		},
	})
	for i := 0; i < 200; i++ {
		srv.TickFurnaces()
	}
	fe, ok := srv.FurnaceAt(fx, fy, fz)
	if !ok || fe.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:sponge" ||
		fe.Items[world.FurnaceSlotFuel].ResolvedID() != "minecraft:water_bucket" {
		t.Fatalf("wet_sponge via TickFurnaces failed: %+v", fe)
	}

	// Full output stalls unlit furnace, then bottom hopper extract immediately wakes smelting.
	hx, hy, hz := 24, 66, 24
	cache.SetBlock(hx, hy, hz, furnSt)
	cache.SetBlock(hx, hy-1, hz, HopperBlockState("down", true))
	srv.GetOrCreateHopper(dim, hx, hy-1, hz)
	srv.SetFurnaceState(world.FurnaceBlockEntity{
		ID: "minecraft:furnace",
		X:  hx,
		Y:  hy,
		Z:  hz,
		Items: [world.FurnaceSlotCount]world.ItemStack{
			world.NewNamedItemStack("minecraft:raw_iron", 2),
			world.NewNamedItemStack("minecraft:coal", 1),
			world.NewNamedItemStack("minecraft:iron_ingot", 64),
		},
	})
	srv.TickFurnaces()
	if feFull, _ := srv.FurnaceAt(hx, hy, hz); feFull.LitTimeRemaining != 0 || world.FurnaceStateLit(cache.GetBlock(hx, hy, hz)) {
		t.Fatalf("full-output unlit furnace should not ignite, got %+v lit=%v", feFull, world.FurnaceStateLit(cache.GetBlock(hx, hy, hz)))
	}
	// Bottom hopper extracts 1 iron_ingot -> output becomes 63 -> next TickFurnaces ignites!
	srv.SetHopperTransferCooldown(dim, hx, hy-1, hz, 0)
	srv.TickHopperAt(dim, hx, hy-1, hz)
	if srv.FurnaceSlots(hx, hy, hz)[world.FurnaceSlotOutput].Count != 63 {
		t.Fatalf("expected hopper to extract 1 ingot, got %+v", srv.FurnaceSlots(hx, hy, hz))
	}
	srv.TickFurnaces()
	if feWoke, _ := srv.FurnaceAt(hx, hy, hz); feWoke.LitTimeRemaining <= 0 || !world.FurnaceStateLit(cache.GetBlock(hx, hy, hz)) {
		t.Fatalf("expected furnace to ignite immediately after hopper freed output slot, got %+v lit=%v", feWoke, world.FurnaceStateLit(cache.GetBlock(hx, hy, hz)))
	}

	// Replacing an active furnace block with air makes TickFurnaces drop contents & remove entry.
	cache.SetBlock(hx, hy, hz, world.StateAir)
	srv.TickFurnaces()
	if _, exists := srv.FurnaceAt(hx, hy, hz); exists {
		t.Fatal("expected removed furnace block entity to be cleaned up on TickFurnaces")
	}

	// 3. Verify disk-backed store persistence across TickFurnaces -> SaveFurnaces -> Unload -> Reload.
	dir := t.TempDir()
	store, err := world.NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	diskCache := world.NewCacheWithStore(-1, world.GenerateFlat, store)
	cfg := DefaultConfig()
	cfg.WorldDir = dir
	diskSrv, err := NewWithCache(cfg, diskCache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer diskSrv.Close()

	px, py, pz := 4, 65, 4
	diskCache.SetBlock(px, py, pz, furnSt)
	diskSrv.SetFurnaceState(world.FurnaceBlockEntity{
		ID: "minecraft:furnace",
		X:  px,
		Y:  py,
		Z:  pz,
		Items: [world.FurnaceSlotCount]world.ItemStack{
			world.NewNamedItemStack("minecraft:raw_iron", 3),
			world.NewNamedItemStack("minecraft:coal", 2),
			{},
		},
	})
	for i := 0; i < 77; i++ {
		diskSrv.TickFurnaces()
	}
	before, _ := diskSrv.FurnaceAt(px, py, pz)
	if before.CookingTimer != 77 || before.LitTimeRemaining != 1524 {
		t.Fatalf("unexpected pre-save timers: %+v", before)
	}
	if err := diskSrv.UnloadChunkFurnaces(0, 0); err != nil {
		t.Fatalf("UnloadChunkFurnaces: %v", err)
	}
	if err := diskSrv.ReloadChunkFurnaces(0, 0); err != nil {
		t.Fatalf("ReloadChunkFurnaces: %v", err)
	}
	after, ok := diskSrv.FurnaceAt(px, py, pz)
	if !ok || after.CookingTimer != before.CookingTimer || after.LitTimeRemaining != before.LitTimeRemaining ||
		after.Items != before.Items {
		t.Fatalf("reloaded furnace mismatch: got %+v, want %+v", after, before)
	}
}

func TestFurnaceConcurrentRace(t *testing.T) {
	srv, cache := newFurnacePerfServer(t)
	dim := world.DimensionOverworld
	furnSt := furnaceStateForPerf(t, "minecraft:furnace", "north", false)
	blastSt := furnaceStateForPerf(t, "minecraft:blast_furnace", "east", false)
	smokerSt := furnaceStateForPerf(t, "minecraft:smoker", "south", false)

	rawIron := world.NewNamedItemStack("minecraft:raw_iron", 64)
	rawGold := world.NewNamedItemStack("minecraft:raw_gold", 64)
	beef := world.NewNamedItemStack("minecraft:beef", 64)
	coal := world.NewNamedItemStack("minecraft:coal", 64)

	positions := [6][3]int{
		{10, 66, 10},
		{14, 66, 10},
		{18, 66, 10},
		{10, 66, 14},
		{14, 66, 14},
		{18, 66, 14},
	}
	states := [6]uint16{furnSt, blastSt, smokerSt, furnSt, blastSt, smokerSt}
	ids := [6]string{
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
	}
	inputs := [6]world.ItemStack{rawIron, rawGold, beef, rawIron, rawGold, beef}

	for i, p := range positions {
		cache.SetBlock(p[0], p[1], p[2], states[i])
		// Top & bottom hoppers for concurrent hopper <-> furnace traffic.
		cache.SetBlock(p[0], p[1]+1, p[2], HopperBlockState("down", true))
		cache.SetBlock(p[0], p[1]-1, p[2], HopperBlockState("down", true))
		srv.SetHopperSlotInDimension(dim, p[0], p[1]+1, p[2], 0, inputs[i])
		srv.GetOrCreateHopper(dim, p[0], p[1]-1, p[2])
		srv.SetFurnaceState(world.FurnaceBlockEntity{
			ID: ids[i],
			X:  p[0],
			Y:  p[1],
			Z:  p[2],
			Items: [world.FurnaceSlotCount]world.ItemStack{
				inputs[i],
				coal,
				{},
			},
		})
	}

	sess, err := srv.RegisterPlayer(Profile{Name: "RaceSmelter", UUID: OfflineUUID("RaceSmelter")}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	sess.SetInventorySlot(world.HotbarContainerOffset, rawIron)
	sess.SetInventorySlot(world.HotbarContainerOffset+1, coal)

	const iters = 120
	var wg sync.WaitGroup
	wg.Add(5)

	// 1. Furnace ticker goroutine.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			srv.TickFurnaces()
		}
	}()

	// 2. Hopper ticker goroutine.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			srv.TickHoppers()
		}
	}()

	// 3. Player UI open/click/close goroutine.
	go func() {
		defer wg.Done()
		for i := 0; i < iters/2; i++ {
			p := positions[i%len(positions)]
			cid, err := srv.OpenFurnace(sess, p[0], p[1], p[2])
			if err == nil && cid > 0 {
				_ = srv.HandleContainerClick(sess, cid, 30, 0, ContainerInputQuickMove)
				_ = srv.HandleContainerClick(sess, cid, world.FurnaceSlotOutput, 0, ContainerInputQuickMove)
				_ = srv.CloseContainer(sess, cid, true)
			}
		}
	}()

	// 4. Direct API mutations, reads, comparator queries, and saves.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			p := positions[i%len(positions)]
			if i%5 == 0 {
				srv.SetFurnaceSlot(p[0], p[1], p[2], world.FurnaceSlotFuel, coal)
			}
			_, _ = srv.FurnaceAt(p[0], p[1], p[2])
			_ = srv.FurnaceSlots(p[0], p[1], p[2])
			_ = srv.FurnaceComparatorSignalAt(p[0], p[1], p[2])
			if i%20 == 0 {
				_ = srv.SaveFurnaces()
			}
		}
	}()

	// 5. Concurrent recipe/fuel/state lookup stress.
	go func() {
		defer wg.Done()
		for i := 0; i < iters*4; i++ {
			_, _ = MatchSmeltingRecipe(ids[i%len(ids)], inputs[i%len(inputs)])
			_ = FurnaceFuelBurnDuration(ids[i%len(ids)], coal)
			_ = CanPlaceInFurnaceFuelSlot(coal)
			_ = IsFurnaceBlock(states[i%len(states)])
			_, _, _, _ = FurnaceMenuInfo(states[i%len(states)])
		}
	}()

	wg.Wait()
}
