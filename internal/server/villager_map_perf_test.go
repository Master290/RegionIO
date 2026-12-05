package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"regionio/internal/world"
)

func newPerfTestServer(tb testing.TB) *Server {
	tb.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	tb.Cleanup(func() {
		srv.Close()
	})
	return srv
}

func noopPacketSender(_ int32, _ []byte) error { return nil }

func registerPerfPlayers(tb testing.TB, srv *Server, count int) []*PlayerSession {
	tb.Helper()
	players := make([]*PlayerSession, 0, count)
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("PerfPlayer%02d", i)
		sess, err := srv.RegisterPlayer(Profile{
			Name: name,
			UUID: OfflineUUID(name),
		}, noopPacketSender)
		if err != nil {
			tb.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
		srv.SetPlayerTransform(sess, float64(i*8)+0.5, float64(world.FlatSurfaceY+1), 8.5, float32((i*37)%360), 0, true)
		players = append(players, sess)
	}
	return players
}

func preloadFlatArea(srv *Server, minCX, maxCX, minCZ, maxCZ int32) {
	cache := srv.Chunks()
	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			_ = cache.GetBlock(int(cx<<4), world.FlatSurfaceY, int(cz<<4))
		}
	}
}

func BenchmarkTickVillagersEmpty(b *testing.B) {
	srv := newPerfTestServer(b)
	srv.SetWorldTime(3000, 3000)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickVillagers()
	}
}

func BenchmarkTickVillagersIdle(b *testing.B) {
	for _, n := range []int{32} {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			srv := newPerfTestServer(b)
			preloadFlatArea(srv, -2, 6, -2, 2)
			registerPerfPlayers(b, srv, 4)
			profs := TradingVillagerProfessions()
			for i := 0; i < n; i++ {
				prof := profs[i%len(profs)]
				// Spread villagers out by 10 blocks so they don't all interact pairwise every tick.
				x := float64(i*10) + 0.5
				_, err := srv.SpawnVillager(x, float64(world.FlatSurfaceY+1), 8.5, prof, 2)
				if err != nil {
					b.Fatalf("SpawnVillager: %v", err)
				}
			}
			// Idle morning (tod=1000, outside work hours 2000..9000).
			srv.SetWorldTime(25000, 25000)
			// Warm up initial gossip decay timestamp.
			srv.TickVillagers()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickVillagers()
			}
		})
	}
}

func BenchmarkTickVillagersActive(b *testing.B) {
	for _, n := range []int{32} {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			srv := newPerfTestServer(b)
			preloadFlatArea(srv, -2, 22, -2, 2)
			registerPerfPlayers(b, srv, 8)
			cache := srv.Chunks()
			profs := TradingVillagerProfessions()
			lecternState := testBlockStateByName("minecraft:lectern")
			composterState := testBlockStateByName("minecraft:composter")
			bellState := testBlockStateByName("minecraft:bell")
			cache.SetBlock(0, world.FlatSurfaceY+1, 8, bellState)

			ids := make([]int32, 0, n)
			for i := 0; i < n; i++ {
				prof := profs[i%len(profs)]
				x := float64(i*6) + 0.5
				vid, err := srv.SpawnVillager(x, float64(world.FlatSurfaceY+1), 8.5, prof, 2)
				if err != nil {
					b.Fatalf("SpawnVillager: %v", err)
				}
				ids = append(ids, vid)
				wsX := i*6 + 1
				if prof == VillagerProfessionFarmer && composterState != 0 {
					cache.SetBlock(wsX, world.FlatSurfaceY+1, 8, composterState)
					_, _ = srv.ClaimVillagerWorkstation(vid, world.DimensionOverworld, wsX, world.FlatSurfaceY+1, 8)
				} else if prof == VillagerProfessionLibrarian && lecternState != 0 {
					cache.SetBlock(wsX, world.FlatSurfaceY+1, 8, lecternState)
					_, _ = srv.ClaimVillagerWorkstation(vid, world.DimensionOverworld, wsX, world.FlatSurfaceY+1, 8)
				}
			}
			// Work hours (tod=3000) on day 1.
			srv.SetWorldTime(27000, 27000)
			srv.TickVillagers()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.SetWorldTime(27000+int64(i), 27000+int64(i))
				srv.TickVillagers()
			}
		})
	}
}

func BenchmarkTickMapsIdle(b *testing.B) {
	b.Run("16players", func(b *testing.B) {
		srv := newPerfTestServer(b)
		players := registerPerfPlayers(b, srv, 16)
		// Give players typical non-map items in hotbar/inventory.
		stone := world.NewNamedItemStack("minecraft:stone", 64)
		for _, p := range players {
			p.SetInventorySlot(36, stone)
			p.SetInventorySlot(9, stone)
		}

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.TickMaps()
		}
	})
	b.Run("16players_existing_map", func(b *testing.B) {
		srv := newPerfTestServer(b)
		players := registerPerfPlayers(b, srv, 16)
		stone := world.NewNamedItemStack("minecraft:stone", 64)
		for _, p := range players {
			p.SetInventorySlot(36, stone)
			p.SetInventorySlot(9, stone)
		}
		_, _ = srv.CreateNewMap(0, 0, MapMinScale, true, false, world.DimensionOverworld)

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.TickMaps()
		}
	})
}

func BenchmarkTickMapsHeldRendering(b *testing.B) {
	srv := newPerfTestServer(b)
	// Preload chunks covering a 128x128 scale-0 map around (0, 0): chunks -4..4.
	preloadFlatArea(srv, -4, 4, -4, 4)
	cache := srv.Chunks()
	// Add a water pond and varied terrain blocks to exercise shading and water depth.
	for x := -16; x < 16; x++ {
		for z := -16; z < 16; z++ {
			if (x*x + z*z) < 100 {
				cache.SetBlock(x, world.FlatSurfaceY, z, world.StateWater)
				cache.SetBlock(x, world.FlatSurfaceY-1, z, world.StateWater)
				cache.SetBlock(x, world.FlatSurfaceY-2, z, world.StateWater)
			} else if (x+z)&3 == 0 {
				cache.SetBlock(x, world.FlatSurfaceY+1, z, world.StateStone)
			}
		}
	}

	players := registerPerfPlayers(b, srv, 4)
	// Player 0 holds a filled_map in main hand; player 1 carries it in inventory.
	data, stack := srv.CreateNewMap(0, 0, MapMinScale, true, false, world.DimensionOverworld)
	players[0].SetInventorySlot(36, stack)
	SetSlotMapID(players[0], 36, data.MapID)
	srv.SetPlayerTransform(players[0], 0.5, float64(world.FlatSurfaceY+1), 0.5, 45, 0, true)

	players[1].SetInventorySlot(10, stack)
	SetSlotMapID(players[1], 10, data.MapID)
	srv.SetPlayerTransform(players[1], 12.5, float64(world.FlatSurfaceY+1), -8.5, 180, 0, true)

	// Warm initial full map send.
	srv.TickMaps()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickMaps()
	}
}

func BenchmarkUpdateMapTerrain(b *testing.B) {
	srv := newPerfTestServer(b)
	preloadFlatArea(srv, -4, 4, -4, 4)
	cache := srv.Chunks()
	for x := -32; x < 32; x++ {
		for z := -32; z < 32; z++ {
			if (x*x + z*z) < 256 {
				cache.SetBlock(x, world.FlatSurfaceY, z, world.StateWater)
				cache.SetBlock(x, world.FlatSurfaceY-1, z, world.StateWater)
				cache.SetBlock(x, world.FlatSurfaceY-2, z, world.StateWater)
			} else if (x+z)&7 == 0 {
				cache.SetBlock(x, world.FlatSurfaceY+2, z, world.StateStone)
			}
		}
	}
	data, _ := srv.CreateNewMap(0, 0, MapMinScale, true, false, world.DimensionOverworld)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = srv.UpdateMapTerrainAt(world.DimensionOverworld, 0.5, 0.5, data)
	}
}

func BenchmarkSampleColumnMapColorAndHeight(b *testing.B) {
	srv := newPerfTestServer(b)
	preloadFlatArea(srv, 0, 1, 0, 1)
	cache := srv.Chunks()
	cache.SetBlock(4, world.FlatSurfaceY, 4, world.StateWater)
	cache.SetBlock(4, world.FlatSurfaceY-1, 4, world.StateWater)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _ = sampleColumnMapColorAndHeight(cache, world.DimensionOverworld, i&15, (i>>4)&15)
	}
}

func BenchmarkBlockStateMapColor(b *testing.B) {
	states := []uint16{
		world.StateAir,
		world.StateGrass,
		world.StateWater,
		world.StateStone,
		world.StateDirt,
		world.StateBedrock,
	}
	b.ReportAllocs()
	b.ResetTimer()
	var sink byte
	for i := 0; i < b.N; i++ {
		sink ^= BlockStateMapColor(states[i%len(states)])
	}
	_ = sink
}

func TestBlockStateMapColorTableMatchesBlockNameMapColor(t *testing.T) {
	for st := 0; st < 65536; st++ {
		got := BlockStateMapColor(uint16(st))
		want := byte(MapColorNone)
		if uint16(st) != world.StateAir {
			want = BlockNameMapColor(world.BlockName(uint16(st)))
		}
		if got != want {
			t.Fatalf("BlockStateMapColor(%d %q) = %d, want %d", st, world.BlockName(uint16(st)), got, want)
		}
	}
}

func TestVillagerPOITableAndIDFastPathsParity(t *testing.T) {
	villagerPOITableOnce.Do(initVillagerPOITable)
	for st := 0; st < 65536; st++ {
		u := uint16(st)
		flags := villagerPOIFlags(u)
		prof, isWS := ProfessionForWorkstationState(u)
		gotProfID := flags & villagerPOIProfMask
		if isWS {
			if VillagerProfessionByID(int32(gotProfID)) != prof {
				t.Fatalf("state %d (%q): workstation profID=%d (%q), want %q", u, world.BlockName(u), gotProfID, VillagerProfessionByID(int32(gotProfID)), prof)
			}
		} else if gotProfID != 0 {
			t.Fatalf("state %d (%q): unexpected workstation profID=%d", u, world.BlockName(u), gotProfID)
		}
		if ((flags & villagerPOIBell) != 0) != IsVillageMeetingBellState(u) {
			t.Fatalf("state %d (%q): bell flag mismatch", u, world.BlockName(u))
		}
		if ((flags & villagerPOIBed) != 0) != IsBedBlock(u) {
			t.Fatalf("state %d (%q): bed flag mismatch", u, world.BlockName(u))
		}
		wantFarm := u != world.StateAir && strings.ToLower(world.BlockName(u)) == "minecraft:farmland"
		if ((flags & villagerPOIFarmland) != 0) != wantFarm {
			t.Fatalf("state %d (%q): farmland flag mismatch", u, world.BlockName(u))
		}
	}

	// Verify normalized & unnormalized profession and type ID fast paths.
	for i, p := range AllVillagerProfessions() {
		if got := VillagerProfessionID(p); got != int32(i) {
			t.Fatalf("VillagerProfessionID(%q) = %d, want %d", p, got, i)
		}
		short := strings.ToUpper(strings.TrimPrefix(p, "minecraft:"))
		if got := VillagerProfessionID("  " + short + " "); got != int32(i) {
			t.Fatalf("VillagerProfessionID(%q) = %d, want %d", short, got, i)
		}
		wantTrade := p != VillagerProfessionNone && p != VillagerProfessionNitwit
		if got := CanProfessionTrade(p); got != wantTrade {
			t.Fatalf("CanProfessionTrade(%q) = %v, want %v", p, got, wantTrade)
		}
	}
	for i, vt := range villagerTypesOrdered {
		if got := VillagerTypeID(vt); got != int32(i) {
			t.Fatalf("VillagerTypeID(%q) = %d, want %d", vt, got, i)
		}
		short := strings.ToUpper(strings.TrimPrefix(vt, "minecraft:"))
		if got := VillagerTypeID(" " + short + " "); got != int32(i) {
			t.Fatalf("VillagerTypeID(%q) = %d, want %d", short, got, i)
		}
	}
}

func TestMapChunkSurfaceMatchesColumnSamplerParity(t *testing.T) {
	srv := newPerfTestServer(t)
	preloadFlatArea(srv, -2, 1, -2, 1)
	cache := srv.Chunks()

	glassState := testBlockStateByName("minecraft:glass")
	kelpState := testBlockStateByName("minecraft:kelp")
	bannerState := testBlockStateByName("minecraft:red_banner")

	// Build tricky columns across negative and positive coordinates:
	// 1. Glass (MapColorNone) floating above grass -> must skip glass and report grass.
	if glassState != 0 {
		cache.SetBlock(-3, world.FlatSurfaceY+10, -5, glassState)
	}
	// 2. Water column with kelp inside -> kelp counts toward waterDepth.
	cache.SetBlock(2, world.FlatSurfaceY+1, 3, world.StateStone)
	cache.SetBlock(2, world.FlatSurfaceY+2, 3, world.StateWater)
	if kelpState != 0 {
		cache.SetBlock(2, world.FlatSurfaceY+3, 3, kelpState)
	} else {
		cache.SetBlock(2, world.FlatSurfaceY+3, 3, world.StateWater)
	}
	cache.SetBlock(2, world.FlatSurfaceY+4, 3, world.StateWater)
	// 3. Water separated by air gap -> waterDepth must reset at the gap.
	cache.SetBlock(-7, world.FlatSurfaceY+1, 4, world.StateWater)
	cache.SetBlock(-7, world.FlatSurfaceY+2, 4, world.StateAir)
	cache.SetBlock(-7, world.FlatSurfaceY+3, 4, world.StateWater)
	cache.SetBlock(-7, world.FlatSurfaceY+4, 4, world.StateWater)
	// 4. Completely empty void column -> must return (MinY, MapColorStone, 0).
	for y := world.MinY; y <= world.FlatSurfaceY+2; y++ {
		cache.SetBlock(5, y, -2, world.StateAir)
	}
	// 5. Elevated stone staircase for height shading.
	cache.SetBlock(0, world.FlatSurfaceY+5, 0, world.StateStone)
	cache.SetBlock(0, world.FlatSurfaceY+8, 1, world.StateStone)
	cache.SetBlock(0, world.FlatSurfaceY+2, 2, world.StateStone)

	stateMapColorOnce.Do(initStateMapColorTable)
	for cx := int32(-2); cx <= 1; cx++ {
		for cz := int32(-2); cz <= 1; cz++ {
			var surf mapChunkSurface
			sampleChunkMapSurface(cache, cx, cz, &surf)
			if !surf.loaded {
				t.Fatalf("expected chunk (%d,%d) to be loaded", cx, cz)
			}
			for lx := 0; lx < 16; lx++ {
				for lz := 0; lz < 16; lz++ {
					wx := int(cx<<4) + lx
					wz := int(cz<<4) + lz
					wantY, wantColor, wantDepth := sampleColumnMapColorAndHeight(cache, world.DimensionOverworld, wx, wz)
					ci := lx + lz*16
					if int(surf.topY[ci]) != wantY || surf.topColor[ci] != wantColor || int(surf.waterDepth[ci]) != wantDepth {
						t.Fatalf("column (%d,%d): surface=(y=%d,c=%d,d=%d) != sampler=(y=%d,c=%d,d=%d)",
							wx, wz, surf.topY[ci], surf.topColor[ci], surf.waterDepth[ci], wantY, wantColor, wantDepth)
					}
				}
			}
		}
	}

	// Verify UpdateMapTerrainAt banner verification removes broken banners and preserves intact ones.
	if bannerState != 0 {
		cache.SetBlock(-4, world.FlatSurfaceY+1, -4, bannerState)
		cache.SetBlock(4, world.FlatSurfaceY+1, 4, bannerState)
		m, _ := srv.CreateNewMap(0, 0, MapMinScale, true, false, world.DimensionOverworld)
		if !srv.ToggleMapBanner(world.DimensionOverworld, m.MapID, -4, world.FlatSurfaceY+1, -4, "Keep") {
			t.Fatal("failed to add Keep banner")
		}
		if !srv.ToggleMapBanner(world.DimensionOverworld, m.MapID, 4, world.FlatSurfaceY+1, 4, "Break") {
			t.Fatal("failed to add Break banner")
		}
		// Break the second banner in the world; UpdateMapTerrainAt must remove it automatically.
		cache.SetBlock(4, world.FlatSurfaceY+1, 4, world.StateAir)
		_ = srv.UpdateMapTerrainAt(world.DimensionOverworld, 0.5, 0.5, m)
		m.mu.RLock()
		nBanners := len(m.Banners)
		_, kept := m.Banners[MapBannerMarker{X: -4, Y: world.FlatSurfaceY + 1, Z: -4}.Key()]
		m.mu.RUnlock()
		if nBanners != 1 || !kept {
			t.Fatalf("after breaking 1 of 2 banners: len=%d kept=%v, want 1, true", nBanners, kept)
		}
	}

	// Verify Nether rendering & scale 1 rendering both produce non-empty patches and return nil on second pass.
	netherMap, _ := srv.CreateNewMap(0, 0, MapMinScale, true, false, world.DimensionNether)
	if patch := srv.UpdateMapTerrainAt(world.DimensionNether, 0.5, 0.5, netherMap); patch == nil {
		t.Fatal("expected non-nil patch on first Nether map render")
	}
	if patch := srv.UpdateMapTerrainAt(world.DimensionNether, 0.5, 0.5, netherMap); patch != nil {
		t.Fatal("expected nil patch on unchanged second Nether map render")
	}

	scale1Map, _ := srv.CreateNewMap(0, 0, 1, true, false, world.DimensionOverworld)
	if patch := srv.UpdateMapTerrainAt(world.DimensionOverworld, 0.5, 0.5, scale1Map); patch == nil {
		t.Fatal("expected non-nil patch on first scale-1 map render")
	}
	if patch := srv.UpdateMapTerrainAt(world.DimensionOverworld, 0.5, 0.5, scale1Map); patch != nil {
		t.Fatal("expected nil patch on unchanged second scale-1 map render")
	}
}

func TestVillagerAndMapConcurrentTickRace(t *testing.T) {
	srv := newPerfTestServer(t)
	preloadFlatArea(srv, -2, 2, -2, 2)
	cache := srv.Chunks()
	lecternState := testBlockStateByName("minecraft:lectern")
	composterState := testBlockStateByName("minecraft:composter")
	bellState := testBlockStateByName("minecraft:bell")
	if lecternState != 0 {
		cache.SetBlock(2, world.FlatSurfaceY+1, 2, lecternState)
	}
	if composterState != 0 {
		cache.SetBlock(-2, world.FlatSurfaceY+1, 2, composterState)
	}
	if bellState != 0 {
		cache.SetBlock(0, world.FlatSurfaceY+1, 4, bellState)
	}

	vIDs := make([]int32, 0, 8)
	profs := []string{
		VillagerProfessionFarmer,
		VillagerProfessionLibrarian,
		VillagerProfessionNone,
		VillagerProfessionArmorer,
	}
	for i := 0; i < 8; i++ {
		vid, err := srv.SpawnVillager(float64(i*2), float64(world.FlatSurfaceY+1), 2.5, profs[i%len(profs)], 1)
		if err != nil {
			t.Fatalf("SpawnVillager: %v", err)
		}
		vIDs = append(vIDs, vid)
	}

	mapData, mapStack := srv.CreateNewMap(0, 0, MapMinScale, true, false, world.DimensionOverworld)
	basePlayers := registerPerfPlayers(t, srv, 4)
	basePlayers[0].SetInventorySlot(36, mapStack)
	SetSlotMapID(basePlayers[0], 36, mapData.MapID)
	basePlayers[1].SetInventorySlot(12, mapStack)
	SetSlotMapID(basePlayers[1], 12, mapData.MapID)

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Goroutine 1: 20-TPS villager & map ticking across work/meet/rest hours.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for tick := int64(0); tick < 60; tick++ {
			tod := (tick * 400) % TicksPerDay
			srv.SetWorldTime(24000+tick*400, 24000+tod)
			srv.TickVillagers()
			srv.TickMaps()
		}
		close(stop)
	}()

	// Goroutine 2: Concurrent player join/move/map-hold/leave churn.
	wg.Add(1)
	go func() {
		defer wg.Done()
		idx := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			idx++
			name := fmt.Sprintf("ChurnP%d", idx)
			sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, noopPacketSender)
			if err == nil {
				srv.SetPlayerTransform(sess, float64(idx%16), float64(world.FlatSurfaceY+1), float64((idx*3)%16), float32(idx*15), 0, true)
				sess.SetInventorySlot(36, mapStack)
				SetSlotMapID(sess, 36, mapData.MapID)
				srv.UnregisterPlayer(sess)
			}
		}
	}()

	// Goroutine 3: Concurrent villager XP, restock, and trade queries.
	wg.Add(1)
	go func() {
		defer wg.Done()
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			vid := vIDs[i%len(vIDs)]
			i++
			_, _ = srv.VillagerState(vid)
			if i%5 == 0 {
				srv.AddVillagerXP(vid, 1)
			}
			if i%7 == 0 {
				srv.RestockVillager(vid)
			}
		}
	}()

	// Goroutine 4: Concurrent world terrain edits while maps render and villagers scan POIs.
	wg.Add(1)
	go func() {
		defer wg.Done()
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			i++
			st := world.StateStone
			if i&1 == 0 {
				st = world.StateWater
			}
			cache.SetBlock(i%12-6, world.FlatSurfaceY+1, (i/12)%12-6, st)
		}
	}()

	wg.Wait()
}
