package server

import (
	"fmt"
	"math/rand"
	"testing"

	"regionio/internal/world"
)

func newMiscPerfServer(tb testing.TB) (*Server, *world.Cache) {
	tb.Helper()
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

func registerMiscPerfPlayers(tb testing.TB, srv *Server, count int, y float64) []*PlayerSession {
	tb.Helper()
	players := make([]*PlayerSession, 0, count)
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("MiscPerf%d", i)
		sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
			return nil
		})
		if err != nil {
			tb.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
		srv.SetPlayerTransform(sess, float64(8+(i%4)*8)+0.5, y, float64(8+(i/4)*8)+0.5, 0, 0, true)
		players = append(players, sess)
	}
	return players
}

func spawnBackgroundMobs(tb testing.TB, srv *Server, count int, baseX, baseY, baseZ float64) {
	tb.Helper()
	for i := 0; i < count; i++ {
		x := baseX + float64((i%16)*6)
		z := baseZ + float64((i/16)*6)
		_, _ = srv.SpawnMob(x, baseY, z, "minecraft:zombie")
	}
}

// --- 1. Weather (clock.go) ---

func BenchmarkTickWeatherIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 65.0)
	srv.SetWeather(WeatherClear, 1_000_000_000)
	rng := rand.New(rand.NewSource(42))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickWeather(rng)
	}
}

func BenchmarkTickWeatherActive(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 65.0)
	srv.SetWorldTime(100, 14000) // night
	srv.SetWeather(WeatherThunder, 1_000_000_000)
	rng := rand.New(rand.NewSource(42))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%64 == 0 {
			srv.clock.mu.Lock()
			srv.clock.clearTime = 0
			srv.clock.rainTime = 1
			srv.clock.thunderTime = 1
			srv.clock.mu.Unlock()
		}
		srv.TickWeather(rng)
		_ = srv.IsRaining()
		_ = srv.IsThundering()
		_ = srv.SkyDarkening()
		_ = srv.TrySkipNightBySleep()
	}
}

// --- 2. Lingering Clouds (potion.go) ---

func BenchmarkTickLingeringCloudsIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 5.0)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickLingeringClouds()
	}
}

func BenchmarkTickLingeringCloudsActive(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 5.0)
	spawnBackgroundMobs(b, srv, 64, 0, 5.0, 0)

	st := srv.lingeringCloudState()
	for i := 0; i < 8; i++ {
		px := float64(8+(i%4)*8) + 0.5
		pz := float64(8+(i/4)*8) + 0.5
		id := srv.SpawnLingeringPotionCloud(world.DimensionOverworld, px, 5.0, pz, PotionSwiftness)
		st.mu.Lock()
		if c := st.clouds[id]; c != nil {
			c.Duration = 1_000_000_000
			c.RadiusPerTick = 0
			c.RadiusOnUse = 0
			c.Age = int32(i)
		}
		st.mu.Unlock()
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickLingeringClouds()
	}
}

// --- 3. Raids (raid_lifecycle.go) ---

func BenchmarkTickRaidsIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 5.0)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickRaids()
	}
}

func BenchmarkTickRaidsActive(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	players := registerMiscPerfPlayers(b, srv, 16, 5.0)
	spawnBackgroundMobs(b, srv, 64, 128, 5.0, 128)

	// Place villagers near two village centers so raids remain active and don't trigger defeat.
	for r := 0; r < 2; r++ {
		cx := float64(16 + r*160)
		cz := 16.0
		_, _ = srv.SpawnMob(cx, 5.0, cz, MobTypeVillager)
		raid := srv.StartOrAbsorbRaid(world.DimensionOverworld, cx, 5.0, cz, 1, players[0])
		if raid == nil {
			b.Fatalf("StartOrAbsorbRaid failed")
		}
		rm := srv.raidManager()
		rm.mu.Lock()
		if live := rm.raids[raid.ID]; live != nil {
			live.PreWaveTicks = 0
		}
		rm.mu.Unlock()
		if _, err := srv.SpawnNextRaidWave(raid.ID); err != nil {
			b.Fatalf("SpawnNextRaidWave: %v", err)
		}
	}

	rm := srv.raidManager()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%128 == 0 {
			rm.mu.Lock()
			for _, r := range rm.raids {
				if r != nil {
					r.TicksActive = 1
				}
			}
			rm.mu.Unlock()
			for _, p := range players {
				p.mu.Lock()
				p.health = 20.0
				p.mu.Unlock()
			}
		}
		srv.TickRaids()
	}
}

// --- 4. Phantoms (phantom.go) ---

func BenchmarkTickPhantomSpawnerIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 70.0)
	rng := rand.New(rand.NewSource(42))
	// Prime the spawner so it's initialized and between 1200-tick intervals.
	srv.TickPhantomSpawner(rng)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%1000 == 0 {
			mgr := srv.phantomManager()
			mgr.mu.Lock()
			mgr.ticksSinceLastCheck = 1
			mgr.mu.Unlock()
		}
		srv.TickPhantomSpawner(rng)
	}
}

func BenchmarkTickPhantomSpawnerActive(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	players := registerMiscPerfPlayers(b, srv, 16, 70.0)
	srv.SetWorldTime(1000, 14000) // night
	for _, p := range players {
		srv.SetPlayerTimeSinceRest(p, 50000) // below threshold so we benchmark full eligibility check without unbounded spawning
	}
	rng := rand.New(rand.NewSource(42))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.ResetPhantomSpawnerTimer()
		srv.TickPhantomSpawner(rng)
	}
}

func BenchmarkTickPhantomsIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 70.0)
	rng := rand.New(rand.NewSource(42))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickPhantoms(rng)
	}
}

func BenchmarkTickPhantomsActive(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	players := registerMiscPerfPlayers(b, srv, 16, 65.0)
	srv.SetWorldTime(1000, 14000) // night so phantoms don't burn
	spawnBackgroundMobs(b, srv, 64, 0, 65.0, 0)

	for i := 0; i < 8; i++ {
		p := players[i%len(players)]
		snap := p.Snapshot()
		id, err := srv.SpawnPhantom(world.DimensionOverworld, snap.X, snap.Y+22.0, snap.Z, p)
		if err != nil {
			b.Fatalf("SpawnPhantom: %v", err)
		}
		if i%2 == 0 {
			srv.SetPhantomPhase(id, PhantomPhaseSwooping)
		}
	}
	rng := rand.New(rand.NewSource(42))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%64 == 0 {
			for _, p := range players {
				p.mu.Lock()
				p.health = 20.0
				p.mu.Unlock()
			}
		}
		srv.TickPhantoms(rng)
	}
}

// --- 5. Firework Rockets (firework.go) ---

func BenchmarkTickFireworkRocketsIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 65.0)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickFireworkRockets()
	}
}

func BenchmarkTickFireworkRocketsActive(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	players := registerMiscPerfPlayers(b, srv, 16, 80.0)
	spawnBackgroundMobs(b, srv, 64, 0, 5.0, 0)

	fw := FireworksComponent{FlightDuration: 3}
	var rocketIDs []int32
	for i := 0; i < 8; i++ {
		var attached *PlayerSession
		shotAtAngle := false
		vx, vy, vz := 0.01, 0.05, 0.01
		if i < 2 {
			attached = players[i]
			attached.mu.Lock()
			attached.onGround = false
			attached.mu.Unlock()
			attached.SetInventorySlot(ArmorSlotChest, world.NewNamedItemStack(ElytraItemID, 1))
			if !srv.StartPlayerFallFlying(attached) {
				b.Fatalf("StartPlayerFallFlying failed")
			}
		} else if i >= 5 {
			shotAtAngle = true
			vx, vy, vz = 0.5, 0.0, 0.0
		}
		id, _ := srv.SpawnFireworkRocket(
			world.DimensionOverworld,
			float64(16+i*8), 90.0, 16.0,
			vx, vy, vz,
			fw, attached, players[0], shotAtAngle,
		)
		rocketIDs = append(rocketIDs, id)
	}

	mgr := srv.fireworkManager()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%16 == 0 {
			mgr.mu.Lock()
			for idx, id := range rocketIDs {
				if st := mgr.rockets[id]; st != nil {
					st.Life = 0
					st.Lifetime = 1000
					if st.AttachedPlayer == nil {
						st.X = float64(16 + idx*8)
						st.Y = 90.0
						st.Z = 16.0
						if !st.ShotAtAngle {
							st.VX, st.VY, st.VZ = 0.01, 0.05, 0.01
						}
					}
				}
			}
			mgr.mu.Unlock()
		}
		srv.TickFireworkRockets()
	}
}

// --- 6. Wind Charges (windcharge.go) ---

func BenchmarkTickWindChargesIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 65.0)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickWindCharges()
	}
}

func BenchmarkTickWindChargesActive(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	players := registerMiscPerfPlayers(b, srv, 16, 5.0)
	spawnBackgroundMobs(b, srv, 128, 0, 5.0, 0)

	var chargeIDs []int32
	for i := 0; i < 8; i++ {
		id, err := srv.SpawnWindCharge(
			world.DimensionOverworld,
			float64(16+i*8), 90.0, 16.0,
			1.5, 0.0, 0.0,
			players[0].EntityID, false,
		)
		if err != nil {
			b.Fatalf("SpawnWindCharge: %v", err)
		}
		chargeIDs = append(chargeIDs, id)
	}

	mgr := srv.windChargeManager()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%8 == 0 {
			mgr.mu.Lock()
			for idx, id := range chargeIDs {
				if st := mgr.charges[id]; st != nil {
					st.AgeTicks = 10
				}
				srv.entities.Update(id, func(e *world.Entity) {
					e.X = float64(16 + idx*8)
					e.Y = 90.0
					e.Z = 16.0
				})
			}
			mgr.mu.Unlock()
		}
		srv.TickWindCharges()
	}
}

// --- Combined 20-TPS Idle Tick across all 6 subsystems ---

func BenchmarkMiscSubsystemTicksCombinedIdle(b *testing.B) {
	srv, _ := newMiscPerfServer(b)
	registerMiscPerfPlayers(b, srv, 16, 65.0)
	srv.SetWeather(WeatherClear, 1_000_000_000)
	rng := rand.New(rand.NewSource(42))
	srv.TickPhantomSpawner(rng)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%1000 == 0 {
			mgr := srv.phantomManager()
			mgr.mu.Lock()
			mgr.ticksSinceLastCheck = 1
			mgr.mu.Unlock()
		}
		srv.TickWeather(rng)
		srv.TickLingeringClouds()
		srv.TickRaids()
		srv.TickPhantomSpawner(rng)
		srv.TickPhantoms(rng)
		srv.TickFireworkRockets()
		srv.TickWindCharges()
	}
}

// ============================================================================
// Parity & Concurrent -race Tests
// ============================================================================

func TestMiscTickParityWeatherAndSleep(t *testing.T) {
	srv, _ := newMiscPerfServer(t)
	var gotEvents [][2]any
	sess, err := srv.RegisterPlayer(Profile{Name: "WeatherParity", UUID: OfflineUUID("WeatherParity")}, func(id int32, body []byte) error {
		if id == 0x26 && len(body) == 5 {
			gotEvents = append(gotEvents, [2]any{body[0], append([]byte(nil), body...)})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(sess, 8.5, 5.0, 8.5, 0, 0, true)

	// Verify pre-encoded weather game events match EncodeWeatherGameEvent byte-for-byte.
	checkBytes := func(name string, got, want []byte) {
		t.Helper()
		if string(got) != string(want) {
			t.Fatalf("%s = %x, want %x", name, got, want)
		}
	}
	checkBytes("beginRain", pktWeatherBeginRain, EncodeWeatherGameEvent(GameEventBeginRaining, 0))
	checkBytes("rainOn", pktWeatherRainOn, EncodeWeatherGameEvent(GameEventRainLevelChange, 1.0))
	checkBytes("endRain", pktWeatherEndRain, EncodeWeatherGameEvent(GameEventEndRaining, 0))
	checkBytes("rainOff", pktWeatherRainOff, EncodeWeatherGameEvent(GameEventRainLevelChange, 0.0))
	checkBytes("thunderOn", pktWeatherThunderOn, EncodeWeatherGameEvent(GameEventThunderLevelChange, 1.0))
	checkBytes("thunderOff", pktWeatherThunderOff, EncodeWeatherGameEvent(GameEventThunderLevelChange, 0.0))

	// Flip from clear -> rain + thunder on next tick.
	srv.SetWeather(WeatherClear, 1)
	rng := rand.New(rand.NewSource(7))
	srv.TickWeather(rng) // clearTime 1 -> 0
	srv.clock.mu.Lock()
	srv.clock.rainTime = 1
	srv.clock.thunderTime = 1
	srv.clock.mu.Unlock()
	srv.TickWeather(rng)
	if !srv.IsRaining() || !srv.IsThundering() {
		t.Fatalf("expected raining+thundering after timer expiry, got rain=%v thunder=%v", srv.IsRaining(), srv.IsThundering())
	}

	// Nighttime sleep fast-skip when nobody is sleeping, then full skip when player sleeps.
	srv.SetWorldTime(100, 14000)
	if srv.TrySkipNightBySleep() {
		t.Fatalf("expected TrySkipNightBySleep=false with 0 sleeping players")
	}
	sleeping, eligible := srv.SleepingPlayerCount()
	if sleeping != 0 || eligible != 1 {
		t.Fatalf("SleepingPlayerCount() = (%d, %d), want (0, 1)", sleeping, eligible)
	}
	if !srv.SetPlayerSleeping(sess, true) {
		t.Fatalf("expected SetPlayerSleeping to skip night for sole player")
	}
	if srv.IsRaining() || srv.IsThundering() || srv.IsPlayerSleeping(sess) {
		t.Fatalf("expected morning clear weather and awake player after sleep skip")
	}
}

func TestMiscTickParityLingeringClouds(t *testing.T) {
	srv, _ := newMiscPerfServer(t)
	players := registerMiscPerfPlayers(t, srv, 2, 5.0)

	// 1. Potion cloud applies 0.25x duration after WaitTime on age%5==0 and shrinks on use.
	cid := srv.SpawnLingeringPotionCloud(world.DimensionOverworld, 8.5, 5.0, 8.5, PotionSwiftness)
	if cid <= 0 {
		t.Fatalf("SpawnLingeringPotionCloud failed")
	}
	applied := 0
	for tick := 0; tick < 12; tick++ {
		applied += srv.TickLingeringClouds()
	}
	if applied == 0 {
		t.Fatalf("expected lingering potion cloud to apply effect after WaitTime")
	}
	eff, ok := players[0].PlayerEffect(EffectSpeed)
	if !ok || eff.Duration <= 0 || eff.Duration > 3600/4 {
		t.Fatalf("expected 0.25x speed effect on player, got (%+v, %v)", eff, ok)
	}

	// 2. Creeper lingering cloud (direct st.clouds insert from creeper_skeleton_tick_parity_2612.go)
	// must also be ticked properly by optimized TickLingeringClouds.
	creeperCID := srv.SpawnCreeperLingeringCloud(world.DimensionOverworld, 16.5, 5.0, 8.5, []StatusEffectInstance{
		NewStatusEffectInstance(EffectRegeneration, 200, 0),
	})
	if creeperCID <= 0 {
		t.Fatalf("SpawnCreeperLingeringCloud failed")
	}
	applied2 := 0
	for tick := 0; tick < 15; tick++ {
		applied2 += srv.TickLingeringClouds()
	}
	if applied2 == 0 {
		t.Fatalf("expected creeper lingering cloud to apply effect")
	}
	if !players[1].HasPlayerEffect(EffectRegeneration) {
		t.Fatalf("expected player 1 to receive regeneration from creeper cloud")
	}
}

func TestMiscTickParityRaidsAndVillagePresence(t *testing.T) {
	srv, cache := newMiscPerfServer(t)
	players := registerMiscPerfPlayers(t, srv, 2, 5.0)

	// Verify raidsDisabledFast matches GameRuleBool("disableRaids").
	if srv.raidsDisabledFast() != srv.GameRuleBool("disableRaids") {
		t.Fatalf("default raidsDisabledFast mismatch")
	}
	srv.SetGameRuleBool("disableRaids", true)
	if !srv.raidsDisabledFast() {
		t.Fatalf("expected raidsDisabledFast=true")
	}
	srv.SetGameRuleBool("disableRaids", false)
	if srv.raidsDisabledFast() {
		t.Fatalf("expected raidsDisabledFast=false")
	}

	// Verify hasVillagePresenceAtFast matches HasVillagePresenceAt across all presence cases.
	var entBuf []world.Entity
	checkPresence := func(label string, x, y, z float64) {
		t.Helper()
		want := srv.HasVillagePresenceAt(world.DimensionOverworld, x, y, z, DefaultRaidRadius)
		got, nextBuf := srv.hasVillagePresenceAtFast(world.DimensionOverworld, x, y, z, DefaultRaidRadius, entBuf)
		entBuf = nextBuf
		if got != want {
			t.Fatalf("hasVillagePresenceAtFast(%s) = %v, want %v", label, got, want)
		}
	}
	checkPresence("empty", 200, 5, 200)

	// Unclaimed bed block within 8 blocks.
	bedState, ok := world.DefaultBlockStateID("minecraft:red_bed")
	if ok {
		cache.SetBlock(200, 5, 200, bedState)
		checkPresence("bed_block_only", 200, 5, 200)
	}

	// Claimed workstation ONLY (suppresses bed block scan -> false, matching FindVillageCenterNear).
	sm := srv.villagerSocial()
	sm.mu.Lock()
	sm.jobSiteByEntity[9999] = VillagerPOISite{Dimension: world.DimensionOverworld, Pos: world.BlockPos{X: 202, Y: 5, Z: 202}}
	sm.mu.Unlock()
	checkPresence("jobsite_suppresses_bed_block", 200, 5, 200)

	// Claimed bed POI -> true.
	sm.mu.Lock()
	sm.bedByEntity[9999] = VillagerPOISite{Dimension: world.DimensionOverworld, Pos: world.BlockPos{X: 204, Y: 5, Z: 204}}
	sm.mu.Unlock()
	checkPresence("claimed_bed", 200, 5, 200)

	// Living villager at another coordinate -> true.
	_, _ = srv.SpawnMob(16.5, 5.0, 16.5, MobTypeVillager)
	checkPresence("living_villager", 16.5, 5.0, 16.5)

	// Full Bad Omen -> Raid Omen -> Raid start -> wave tick -> Victory via TickRaids.
	srv.ApplyPlayerEffect(players[0], NewStatusEffectInstance(EffectBadOmen, 600, 0))
	srv.SetPlayerTransform(players[0], 16.5, 5.0, 16.5, 0, 0, true)
	srv.TickRaids()
	if !players[0].HasPlayerEffect(EffectRaidOmen) {
		t.Fatalf("expected Bad Omen to convert into Raid Omen inside village")
	}
	srv.RemovePlayerEffect(players[0], EffectRaidOmen)
	srv.ApplyPlayerEffect(players[0], NewStatusEffectInstance(EffectRaidOmen, 1, 0))
	srv.TickRaids()
	raids := srv.ActiveRaids()
	if len(raids) != 1 {
		t.Fatalf("expected 1 active raid after Raid Omen expiry, got %d", len(raids))
	}
	rm := srv.raidManager()
	rm.mu.Lock()
	rm.raids[raids[0].ID].PreWaveTicks = 1
	rm.raids[raids[0].ID].TotalWaves = 1
	rm.mu.Unlock()
	srv.TickRaids() // spawns wave 1
	srv.TickRaids() // steps wave 1 raiders AI + bossbar sync
	snapRaid, ok := srv.RaidByID(raids[0].ID)
	if !ok || len(snapRaid.Raiders) == 0 {
		t.Fatalf("expected wave 1 raiders spawned, got %+v", snapRaid)
	}
	for eid := range snapRaid.Raiders {
		srv.OnRaiderKilled(eid, players[0])
	}
	afterVictory, ok := srv.RaidByID(raids[0].ID)
	if !ok || afterVictory.Status != RaidStatusVictory {
		t.Fatalf("expected RaidStatusVictory after killing all wave 1 raiders, got %+v", afterVictory)
	}
}

func TestMiscTickParityPhantomsAndSpawner(t *testing.T) {
	srv, _ := newMiscPerfServer(t)
	players := registerMiscPerfPlayers(t, srv, 2, 70.0)

	// Verify phantomSpawnerRulesEnabled matches individual gamerule getters.
	if !srv.phantomSpawnerRulesEnabled() {
		t.Fatalf("expected phantomSpawnerRulesEnabled=true by default")
	}
	srv.SetDoInsomnia(false)
	if srv.phantomSpawnerRulesEnabled() {
		t.Fatalf("expected phantomSpawnerRulesEnabled=false when doInsomnia=false")
	}
	srv.SetDoInsomnia(true)
	srv.SetSpawnMonsters(false)
	if srv.phantomSpawnerRulesEnabled() {
		t.Fatalf("expected phantomSpawnerRulesEnabled=false when spawnMonsters=false")
	}
	srv.SetSpawnMonsters(true)
	if !srv.phantomSpawnerRulesEnabled() {
		t.Fatalf("expected phantomSpawnerRulesEnabled=true after restore")
	}

	// Daytime should spawn 0 phantoms even for insomniac player.
	srv.SetWorldTime(100, 6000)
	srv.SetPlayerTimeSinceRest(players[0], PhantomInsomniaMinTicks+1000)
	srv.ResetPhantomSpawnerTimer()
	if n := srv.TickPhantomSpawner(nil); n != 0 {
		t.Fatalf("expected 0 phantoms spawned during daytime, got %d", n)
	}

	// Nighttime spawns phantoms for insomniac player and tracks phantomCount.
	srv.SetWorldTime(200, 14000)
	srv.ResetPhantomSpawnerTimer()
	if n := srv.TickPhantomSpawner(nil); n <= 0 {
		t.Fatalf("expected phantoms spawned at night for insomniac player, got %d", n)
	}
	mgr := srv.peekPhantomManager()
	if mgr == nil || mgr.phantomCount.Load() <= 0 {
		t.Fatalf("expected phantomCount > 0 after spawn")
	}

	// Cat scare aborts swoop via hissCatsNearPhantomFast.
	catID, err := srv.SpawnMob(players[0].Snapshot().X, 70.0, players[0].Snapshot().Z, MobTypeCat)
	if err != nil || catID <= 0 {
		t.Fatalf("SpawnMob(cat): id=%d err=%v", catID, err)
	}
	foundCatID, _, _, _, found := srv.FindCatOrOcelotNearPosition(world.DimensionOverworld, players[0].Snapshot().X, 70.0, players[0].Snapshot().Z, 16.0)
	if !found || foundCatID != catID {
		t.Fatalf("FindCatOrOcelotNearPosition = (%d, %v), want (%d, true)", foundCatID, found, catID)
	}
	pid, err := srv.SpawnPhantom(world.DimensionOverworld, players[0].Snapshot().X, 74.0, players[0].Snapshot().Z, players[0])
	if err != nil {
		t.Fatalf("SpawnPhantom: %v", err)
	}
	srv.SetPhantomPhase(pid, PhantomPhaseSwooping)
	srv.TickPhantoms(nil)
	pst, ok := srv.GetPhantomState(pid)
	if !ok || !pst.ScaredByCat || pst.Phase != PhantomPhaseCircling {
		t.Fatalf("expected cat to scare swooping phantom back to circling, got %+v", pst)
	}

	// Peaceful despawns all phantoms and resets phantomCount to 0.
	srv.SetDifficulty(DifficultyPeaceful)
	srv.TickPhantoms(nil)
	if mgr.phantomCount.Load() != 0 {
		t.Fatalf("expected phantomCount == 0 after Peaceful tick, got %d", mgr.phantomCount.Load())
	}
}

func TestMiscTickParityFireworksAndWindCharges(t *testing.T) {
	srv, cache := newMiscPerfServer(t)
	players := registerMiscPerfPlayers(t, srv, 2, 80.0)

	// 1. Firework rocket: Elytra attached boost + upward flight + crossbow-shot collision detonation.
	flier := players[0]
	flier.mu.Lock()
	flier.onGround = false
	flier.mu.Unlock()
	flier.SetInventorySlot(ArmorSlotChest, world.NewNamedItemStack(ElytraItemID, 1))
	if !srv.StartPlayerFallFlying(flier) {
		t.Fatalf("StartPlayerFallFlying failed")
	}
	flier.SetElytraVelocity(0, 0, 0.2)
	attID, _ := srv.SpawnFireworkRocket(
		world.DimensionOverworld, 8.5, 80.0, 8.5, 0, 0, 0.2,
		FireworksComponent{FlightDuration: 1}, flier, flier, false,
	)
	srv.TickFireworkRockets()
	_, _, vzAfter := flier.ElytraVelocity()
	if vzAfter <= 0.2 {
		t.Fatalf("expected attached firework rocket to boost Elytra velocity, got vz=%f", vzAfter)
	}
	srv.StopPlayerFallFlying(flier)
	srv.TickFireworkRockets() // stopping fall-flying detonates attached rocket immediately
	if _, exists := srv.FireworkRocketStateByID(attID); exists {
		t.Fatalf("expected attached firework rocket to detonate when player stops fall-flying")
	}

	// Crossbow-shot angled firework hits mob and deals star damage.
	targetMobID, err := srv.SpawnMob(32.0, 5.0, 32.0, "minecraft:zombie")
	if err != nil {
		t.Fatalf("SpawnMob(zombie): %v", err)
	}
	hpBefore := srv.MobHealth(targetMobID)
	shotID, _ := srv.SpawnFireworkRocket(
		world.DimensionOverworld, 31.0, 5.9, 32.0, 1.0, 0, 0,
		FireworksComponent{
			FlightDuration: 2,
			Explosions:     []FireworkExplosion{{Shape: FireworkShapeSmallBall, Colors: []int32{0xFF0000}}},
		},
		nil, flier, true,
	)
	srv.TickFireworkRockets()
	if _, exists := srv.FireworkRocketStateByID(shotID); exists {
		t.Fatalf("expected angled firework rocket to detonate on mob collision")
	}
	if hpAfter := srv.MobHealth(targetMobID); hpAfter >= hpBefore {
		t.Fatalf("expected firework star explosion to damage mob (hp %f -> %f)", hpBefore, hpAfter)
	}
	if fwMgr := srv.peekFireworkManager(); fwMgr == nil || fwMgr.rocketCount.Load() != 0 {
		t.Fatalf("expected rocketCount == 0 after all rockets detonated")
	}

	// 2. Wind charge: IsWindChargeEntityType parity, direct mob hit + lever toggle.
	if !IsWindChargeEntityType(WindChargeEntityType) || !IsWindChargeEntityType(BreezeWindChargeEntityType) ||
		!IsWindChargeEntityType("  MINECRAFT:WIND_CHARGE ") || IsWindChargeEntityType("minecraft:zombie") {
		t.Fatalf("IsWindChargeEntityType parity failure")
	}
	leverSt, ok := world.BlockStateByName("minecraft:lever", map[string]string{
		"face":    "floor",
		"facing":  "north",
		"powered": "false",
	})
	if ok {
		cache.SetBlock(48, 4, 48, world.StateStone)
		cache.SetBlock(48, 5, 48, leverSt)
	}
	wcMobID, err := srv.SpawnMob(48.5, 5.0, 48.5, "minecraft:zombie")
	if err != nil {
		t.Fatalf("SpawnMob(zombie for wind charge): %v", err)
	}
	wcHPBefore := srv.MobHealth(wcMobID)
	wcID, err := srv.SpawnWindCharge(world.DimensionOverworld, 47.2, 5.8, 48.5, 1.5, 0, 0, players[0].EntityID, false)
	if err != nil {
		t.Fatalf("SpawnWindCharge: %v", err)
	}
	srv.TickWindCharges()
	if _, exists := srv.GetWindChargeState(wcID); exists {
		t.Fatalf("expected wind charge to detonate on mob hit")
	}
	if wcHPAfter := srv.MobHealth(wcMobID); wcHPAfter >= wcHPBefore {
		t.Fatalf("expected wind charge direct hit damage (hp %f -> %f)", wcHPBefore, wcHPAfter)
	}
	if ok {
		_, props, _ := world.BlockStateProperties(cache.GetBlock(48, 5, 48))
		if props["powered"] != "true" {
			t.Fatalf("expected wind charge burst to toggle lever powered=true, got %q", props["powered"])
		}
	}
	if wcMgr := srv.peekWindChargeManager(); wcMgr == nil || wcMgr.chargeCount.Load() != 0 {
		t.Fatalf("expected chargeCount == 0 after wind charge detonated")
	}
}

func TestMiscSubsystemsConcurrentRace(t *testing.T) {
	srv, _ := newMiscPerfServer(t)
	basePlayers := registerMiscPerfPlayers(t, srv, 6, 70.0)
	srv.SetWorldTime(1000, 14000)

	// Seed active entities across all 6 subsystems.
	_, _ = srv.SpawnMob(16.5, 70.0, 16.5, MobTypeVillager)
	raid := srv.StartOrAbsorbRaid(world.DimensionOverworld, 16.5, 70.0, 16.5, 1, basePlayers[0])
	if raid != nil {
		rm := srv.raidManager()
		rm.mu.Lock()
		if live := rm.raids[raid.ID]; live != nil {
			live.PreWaveTicks = 0
		}
		rm.mu.Unlock()
		_, _ = srv.SpawnNextRaidWave(raid.ID)
	}

	stop := make(chan struct{})
	done := make(chan struct{}, 4)

	// Goroutine 1: 20-TPS subsystem tick loop.
	go func() {
		defer func() { done <- struct{}{} }()
		rng := rand.New(rand.NewSource(101))
		for i := 0; i < 60; i++ {
			srv.TickWeather(rng)
			srv.TrySkipNightBySleep()
			srv.TickLingeringClouds()
			srv.TickRaids()
			srv.TickPhantomSpawner(rng)
			srv.TickPhantoms(rng)
			srv.TickFireworkRockets()
			srv.TickWindCharges()
		}
		close(stop)
	}()

	// Goroutine 2: concurrent player join/move/effects/sleep/leave.
	go func() {
		defer func() { done <- struct{}{} }()
		for idx := 1; idx <= 32; idx++ {
			select {
			case <-stop:
				return
			default:
			}
			name := fmt.Sprintf("RaceMisc%d", idx)
			sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
				return nil
			})
			if err == nil {
				srv.SetPlayerTransform(sess, 16.5+float64(idx%8), 70.0, 16.5, 0, 0, true)
				srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectBadOmen, 100, 0))
				srv.SetPlayerTimeSinceRest(sess, PhantomInsomniaMinTicks+100)
				_ = srv.SetPlayerSleeping(sess, true)
				_ = srv.SetPlayerSleeping(sess, false)
				srv.UnregisterPlayer(sess)
			}
		}
	}()

	// Goroutine 3: concurrent spawning of clouds, phantoms, fireworks, wind charges.
	go func() {
		defer func() { done <- struct{}{} }()
		for idx := 1; idx <= 16; idx++ {
			select {
			case <-stop:
				return
			default:
			}
			srv.SpawnLingeringPotionCloud(world.DimensionOverworld, 16.5, 70.0, 16.5, PotionSwiftness)
			if idx%4 == 0 {
				_, _ = srv.SpawnPhantom(world.DimensionOverworld, 16.5, 92.0, 16.5, basePlayers[0])
			}
			_, _ = srv.SpawnFireworkRocket(
				world.DimensionOverworld, 24.5, 90.0, 24.5, 0.2, 0.1, 0.2,
				FireworksComponent{FlightDuration: 1}, nil, basePlayers[0], idx%2 == 0,
			)
			_, _ = srv.SpawnWindCharge(world.DimensionOverworld, 24.5, 90.0, 24.5, 1.5, 0, 0, basePlayers[0].EntityID, idx%2 == 0)
		}
	}()

	// Goroutine 4: concurrent weather / gamerule reads & flips.
	go func() {
		defer func() { done <- struct{}{} }()
		for idx := 1; idx <= 60; idx++ {
			select {
			case <-stop:
				return
			default:
			}
			if idx%3 == 0 {
				srv.SetWeather(WeatherRain, 100)
			} else if idx%3 == 1 {
				srv.SetWeather(WeatherThunder, 100)
			} else {
				srv.SetWeather(WeatherClear, 100)
			}
			_ = srv.IsRaining()
			_ = srv.IsThundering()
			_ = srv.Weather()
			_ = srv.raidsDisabledFast()
			_ = srv.phantomSpawnerRulesEnabled()
		}
	}()

	for i := 0; i < 4; i++ {
		<-done
	}
}
