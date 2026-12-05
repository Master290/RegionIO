package server

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"regionio/internal/world"
	"regionio/internal/worldgen"
)

func newXPTrialPerfServer(tb testing.TB) (*Server, *world.Cache) {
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

func addXPTrialPerfPlayer(tb testing.TB, srv *Server, name string, x, y, z float64) *PlayerSession {
	tb.Helper()
	sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		tb.Fatalf("RegisterPlayer(%s): %v", name, err)
	}
	sess.mu.Lock()
	sess.gameMode = GameModeSurvival
	sess.mu.Unlock()
	srv.SetPlayerTransform(sess, x, y, z, 0, 0, true)
	return sess
}

func BenchmarkTickExperienceOrbsIdle(b *testing.B) {
	srv, cache := newXPTrialPerfServer(b)
	// Warm loaded chunks and populate realistic background players and non-orb entities.
	for cx := int32(-2); cx <= 4; cx++ {
		for cz := int32(-2); cz <= 4; cz++ {
			_ = cache.GetBlock(int(cx*16), 64, int(cz*16))
		}
	}
	for p := 0; p < 4; p++ {
		addXPTrialPerfPlayer(b, srv, fmt.Sprintf("XPIdlePlayer%d", p), float64(p*16)+0.5, 65.0, 0.5)
	}
	// Add 64 non-orb entities so idle XP ticking reflects a populated world.
	for i := 0; i < 64; i++ {
		srv.entities.Add(&world.Entity{
			TypeID:    1,
			TypeName:  "minecraft:zombie",
			Dimension: world.DimensionOverworld,
			X:         float64(i%16) + 0.5,
			Y:         65.0,
			Z:         float64(i/16) + 0.5,
			Health:    20,
			OnGround:  true,
		})
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickExperienceOrbs()
	}
}

func BenchmarkTickExperienceOrbsActive(b *testing.B) {
	for _, count := range []int{64} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newXPTrialPerfServer(b)
			// Build solid floor across orb/player area.
			for x := -8; x <= 72; x++ {
				for z := -8; z <= 72; z++ {
					cache.SetBlock(x, 64, z, world.StateStone)
				}
			}
			for p := 0; p < 4; p++ {
				px := float64(p*16) + 8.5
				addXPTrialPerfPlayer(b, srv, fmt.Sprintf("XPActivePlayer%d", p), px, 65.0, 8.5)
			}

			type orbInit struct {
				id      int32
				x, y, z float64
			}
			inits := make([]orbInit, 0, count)
			for i := 0; i < count; i++ {
				group := i % 4
				px := float64(group*16) + 8.5
				// Half within attract radius (4..6 blocks), half outside (10..12 blocks).
				offsetX := 4.5 + float64(i%3)*0.75
				if i%2 == 1 {
					offsetX = 10.5 + float64(i%3)*0.75
				}
				oz := 8.5 + float64((i/4)%4-2)*0.75
				// Distinct denominations so orbs stay at count=64 across merge scans.
				id, _ := srv.SpawnExperienceOrb(px+offsetX, 65.0, oz, int32(100+i))
				srv.entities.Update(id, func(e *world.Entity) {
					e.PickupDelay = 1_000_000_000
					e.Age = i % ExperienceOrbScanIntervalTicks
				})
				inits = append(inits, orbInit{id: id, x: px + offsetX, y: 65.0, z: oz})
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i > 0 && i&255 == 0 {
					b.StopTimer()
					for idx, o := range inits {
						srv.entities.Update(o.id, func(e *world.Entity) {
							e.X, e.Y, e.Z = o.x, o.y, o.z
							e.VelocityX, e.VelocityY, e.VelocityZ = 0, 0, 0
							e.OnGround = true
							e.PickupDelay = 1_000_000_000
							e.Age = idx % ExperienceOrbScanIntervalTicks
						})
					}
					b.StartTimer()
				}
				srv.TickExperienceOrbs()
			}
		})
	}
}

func BenchmarkTickTrialSpawnersAndVaultsEmpty(b *testing.B) {
	srv, cache := newXPTrialPerfServer(b)
	for cx := int32(-2); cx <= 6; cx++ {
		for cz := int32(-2); cz <= 6; cz++ {
			_ = cache.GetBlock(int(cx*16), 64, int(cz*16))
		}
	}
	for p := 0; p < 4; p++ {
		addXPTrialPerfPlayer(b, srv, fmt.Sprintf("TVEmptyPlayer%d", p), float64(p*20)+0.5, 65.0, 0.5)
	}
	// Warm disk load flag once.
	srv.TickTrialSpawnersAndVaults()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickTrialSpawnersAndVaults()
	}
}

func BenchmarkTickTrialSpawnersIdle(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newXPTrialPerfServer(b)
			dim := world.DimensionOverworld
			for i := 0; i < count; i++ {
				x := 16 + (i%8)*8
				z := 16 + (i/8)*8
				y := 65
				cache.SetBlock(x, y, z, MakeTrialSpawnerBlockState(TrialSpawnerStateWaitingForPlayers, false))
				_ = srv.EnsureTrialSpawnerAt(dim, x, y, z)
			}
			// 4 players far outside 14-block detection radius.
			for p := 0; p < 4; p++ {
				px := float64(200+p*20) + 0.5
				_ = cache.GetBlock(int(px), 64, 200)
				addXPTrialPerfPlayer(b, srv, fmt.Sprintf("TrialIdlePlayer%d", p), px, 65.0, 200.5)
			}
			srv.TickTrialSpawnersAndVaults()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickTrialSpawnersAndVaults()
			}
		})
	}
}

func BenchmarkTickTrialSpawnersActive(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newXPTrialPerfServer(b)
			dim := world.DimensionOverworld
			nextMobID := int32(10000)
			srv.SetTrialSpawnerMobSpawnHook(func(dimName string, sx, sy, sz int, entityTypeID, equipTable string, ominous bool, spawnX, spawnY, spawnZ float64) (int32, bool) {
				nextMobID++
				return nextMobID, true
			})
			srv.SetTrialSpawnerMobAliveHook(func(dimName string, entityID int32) bool {
				return true
			})

			// Arrange 16 spawners in 4 clusters of 4, with a survival player in LOS of each cluster.
			coords := make([][3]int, 0, count)
			for i := 0; i < count; i++ {
				cluster := i / 4
				local := i % 4
				cx := 16 + cluster*40
				cz := 16
				x := cx + (local%2)*6
				z := cz + (local/2)*6
				y := 65
				cache.SetBlock(x, y, z, MakeTrialSpawnerBlockState(TrialSpawnerStateWaitingForPlayers, false))
				_ = srv.EnsureTrialSpawnerAt(dim, x, y, z)
				srv.ConfigureTrialSpawnerAt(dim, x, y, z, "minecraft:trial_chamber/breeze/normal", "minecraft:trial_chamber/breeze/ominous", "minecraft:breeze")
				coords = append(coords, [3]int{x, y, z})
			}
			for c := 0; c < 4; c++ {
				px := float64(16+c*40+3) + 0.5
				addXPTrialPerfPlayer(b, srv, fmt.Sprintf("TrialActivePlayer%d", c), px, 65.0, 19.5)
			}
			// Advance enough ticks so all spawners transition to active and reach simultaneous mob cap.
			for t := 0; t < TrialSpawnerDefaultSpawnInterval*3; t++ {
				srv.TickTrialSpawnersAndVaults()
			}
			for _, c := range coords {
				st, _, ok := ParseTrialSpawnerBlockState(cache.GetBlock(c[0], c[1], c[2]))
				if !ok || st != TrialSpawnerStateActive {
					b.Fatalf("spawner at %v state=%q (ok=%v), want active", c, st, ok)
				}
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickTrialSpawnersAndVaults()
			}
		})
	}
}

func BenchmarkTickVaultsIdle(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newXPTrialPerfServer(b)
			dim := world.DimensionOverworld
			for i := 0; i < count; i++ {
				x := 16 + (i%8)*8
				z := 16 + (i/8)*8
				y := 65
				cache.SetBlock(x, y, z, MakeVaultBlockState(VaultStateInactive, "north", false))
				_ = srv.EnsureVaultAt(dim, x, y, z)
			}
			for p := 0; p < 4; p++ {
				px := float64(200+p*20) + 0.5
				_ = cache.GetBlock(int(px), 64, 200)
				addXPTrialPerfPlayer(b, srv, fmt.Sprintf("VaultIdlePlayer%d", p), px, 65.0, 200.5)
			}
			srv.TickTrialSpawnersAndVaults()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickTrialSpawnersAndVaults()
			}
		})
	}
}

func BenchmarkTickVaultsActive(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newXPTrialPerfServer(b)
			dim := world.DimensionOverworld
			coords := make([][3]int, 0, count)
			for i := 0; i < count; i++ {
				cluster := i / 4
				local := i % 4
				cx := 16 + cluster*32
				x := cx + (local%2)*2
				z := 16 + (local/2)*2
				y := 65
				cache.SetBlock(x, y, z, MakeVaultBlockState(VaultStateInactive, "north", i%2 == 1))
				_ = srv.EnsureVaultAt(dim, x, y, z)
				coords = append(coords, [3]int{x, y, z})
			}
			for c := 0; c < 4; c++ {
				px := float64(16+c*32+1) + 0.5
				addXPTrialPerfPlayer(b, srv, fmt.Sprintf("VaultActivePlayer%d", c), px, 65.0, 17.5)
			}
			// Transition all vaults to active.
			srv.TickTrialSpawnersAndVaults()
			for _, c := range coords {
				vs, _, _, ok := ParseVaultBlockState(cache.GetBlock(c[0], c[1], c[2]))
				if !ok || vs != VaultStateActive {
					b.Fatalf("vault at %v state=%q (ok=%v), want active", c, vs, ok)
				}
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickTrialSpawnersAndVaults()
			}
		})
	}
}

func TestXPBlockClassTableAndMotionPacketParity(t *testing.T) {
	initXPBlockClassTable()
	for id := 0; id < 65536; id++ {
		st := uint16(id)
		cls := xpBlockClassTable[st]

		wantPassable := isPassableBlock(st) || st == world.StateWater
		if got := (cls & xpBlockPassableOrWater) != 0; got != wantPassable {
			t.Fatalf("state %d passableOrWater=%v, want %v", st, got, wantPassable)
		}
		_, wantBubble := world.IsBubbleColumnDrag(st)
		if got := (cls & xpBlockBubble) != 0; got != wantBubble {
			t.Fatalf("state %d bubble=%v, want %v", st, got, wantBubble)
		}
		_, _, _, _, amount, hasFluid := world.ClassifyFluidState(st)
		wantFluid := hasFluid && amount > 0
		if got := (cls & xpBlockFluid) != 0; got != wantFluid {
			t.Fatalf("state %d fluid=%v, want %v", st, got, wantFluid)
		}
	}

	cases := []struct {
		id         int32
		vx, vy, vz float64
	}{
		{1, 0, 0, 0},
		{2, 1e-6, -1e-6, 0},
		{42, 0.125, -0.03, 0.25},
		{99999, -2.75, 1.5, 0.001},
		{123456, 12.5, -8.25, 4.75}, // continuation scale > 3
		{7, math.NaN(), 0.5, -0.5},
		{8, 1e20, -1e20, 0},
	}
	var scratch []byte
	for _, tc := range cases {
		want := EncodeSetEntityMotionPacket(tc.id, tc.vx, tc.vy, tc.vz)
		scratch = appendSetEntityMotionPacket(scratch[:0], tc.id, tc.vx, tc.vy, tc.vz)
		if !bytes.Equal(scratch, want) {
			t.Fatalf("appendSetEntityMotionPacket(%+v) = %x, want %x", tc, scratch, want)
		}
	}
}

func TestTrialVaultBlockTablesAndConfigLUTParity(t *testing.T) {
	initTrialVaultBlockTables()
	for id := 0; id < 65536; id++ {
		st := uint16(id)
		if got, want := IsTrialSpawnerBlock(st), world.IsTrialSpawnerBlock(st); got != want {
			t.Fatalf("IsTrialSpawnerBlock(%d) = %v, want %v", st, got, want)
		}
		gotTS, gotTOm, gotTOK := ParseTrialSpawnerBlockState(st)
		wantTS, wantTOm, wantTOK := world.ParseTrialSpawnerBlockState(st)
		if gotTS != wantTS || gotTOm != wantTOm || gotTOK != wantTOK {
			t.Fatalf("ParseTrialSpawnerBlockState(%d) = (%q,%v,%v), want (%q,%v,%v)",
				st, gotTS, gotTOm, gotTOK, wantTS, wantTOm, wantTOK)
		}

		if got, want := IsVaultBlock(st), world.IsVaultBlock(st); got != want {
			t.Fatalf("IsVaultBlock(%d) = %v, want %v", st, got, want)
		}
		gotVS, gotVF, gotVOm, gotVOK := ParseVaultBlockState(st)
		wantVS, wantVF, wantVOm, wantVOK := world.ParseVaultBlockState(st)
		if gotVS != wantVS || gotVF != wantVF || gotVOm != wantVOm || gotVOK != wantVOK {
			t.Fatalf("ParseVaultBlockState(%d) = (%q,%q,%v,%v), want (%q,%q,%v,%v)",
				st, gotVS, gotVF, gotVOm, gotVOK, wantVS, wantVF, wantVOm, wantVOK)
		}
	}

	spawnerStates := []string{
		TrialSpawnerStateInactive,
		TrialSpawnerStateWaitingForPlayers,
		TrialSpawnerStateActive,
		TrialSpawnerStateWaitingForRewardEjection,
		TrialSpawnerStateEjectingReward,
		TrialSpawnerStateCooldown,
		"unknown_state",
		"",
	}
	for _, st := range spawnerStates {
		for _, om := range []bool{false, true} {
			if got, want := MakeTrialSpawnerBlockState(st, om), world.MakeTrialSpawnerBlockState(st, om); got != want {
				t.Fatalf("MakeTrialSpawnerBlockState(%q, %v) = %d, want %d", st, om, got, want)
			}
		}
	}

	vaultStates := []string{VaultStateInactive, VaultStateActive, VaultStateUnlocking, VaultStateEjecting, "bogus", ""}
	facings := []string{"north", "south", "west", "east", "NORTH", " east ", "up", ""}
	for _, vs := range vaultStates {
		for _, fc := range facings {
			for _, om := range []bool{false, true} {
				if got, want := MakeVaultBlockState(vs, fc, om), world.MakeVaultBlockState(vs, fc, om); got != want {
					t.Fatalf("MakeVaultBlockState(%q, %q, %v) = %d, want %d", vs, fc, om, got, want)
				}
			}
		}
	}

	// Verify trial spawner config LUT matches worldgen.LoadLootAndSpawnerRegistry directly.
	reg, err := worldgen.LoadLootAndSpawnerRegistry()
	if err == nil && reg != nil {
		for key, cfg := range reg.TrialSpawners {
			if cfg == nil {
				continue
			}
			for _, name := range []string{key, strings.TrimPrefix(key, "minecraft:")} {
				be := &TrialSpawnerBlockEntity{NormalConfig: name}
				tot, addP, sim, simA, ticks, entID, equip, loot := resolveTrialSpawnerParams(be)
				wantTot := float32(TrialSpawnerDefaultTotalMobs)
				if cfg.TotalMobs > 0 {
					wantTot = cfg.TotalMobs
				}
				wantAddP := float32(TrialSpawnerDefaultAddedPerPlayer)
				if cfg.TotalMobsAddedPerPlayer > 0 {
					wantAddP = cfg.TotalMobsAddedPerPlayer
				}
				wantSim := float32(TrialSpawnerDefaultSimulMobs)
				if cfg.SimultaneousMobs > 0 {
					wantSim = cfg.SimultaneousMobs
				}
				wantSimA := float32(TrialSpawnerDefaultSimulAdded)
				if cfg.SimultaneousMobsAddedPerPlayer > 0 {
					wantSimA = cfg.SimultaneousMobsAddedPerPlayer
				}
				wantTicks := TrialSpawnerDefaultSpawnInterval
				if cfg.TicksBetweenSpawn > 0 {
					wantTicks = cfg.TicksBetweenSpawn
				}
				wantEnt := "minecraft:zombie"
				if p := cfg.PrimaryEntityID(); p != "" {
					wantEnt = p
				}
				wantEquip := cfg.EquipmentLootTable()
				wantLoot := DefaultTrialSpawnerNormalLootTable
				if len(cfg.LootTablesToEject) > 0 && cfg.LootTablesToEject[0].Data != "" {
					wantLoot = cfg.LootTablesToEject[0].Data
				}
				if tot != wantTot || addP != wantAddP || sim != wantSim || simA != wantSimA ||
					ticks != wantTicks || entID != wantEnt || equip != wantEquip || loot != wantLoot {
					t.Fatalf("resolveTrialSpawnerParams(%q) mismatch: got (%v,%v,%v,%v,%d,%q,%q,%q), want (%v,%v,%v,%v,%d,%q,%q,%q)",
						name, tot, addP, sim, simA, ticks, entID, equip, loot,
						wantTot, wantAddP, wantSim, wantSimA, wantTicks, wantEnt, wantEquip, wantLoot)
				}
			}
		}
	}
}

func TestExperienceOrbFluidBubbleSpectatorAndStaleCleanupParity(t *testing.T) {
	srv, cache := newXPTrialPerfServer(t)

	// 1. Water buoyancy: orb inside water floats gently upward.
	cache.SetBlock(10, 65, 10, world.StateWater)
	cache.SetBlock(10, 66, 10, world.StateWater)
	waterOrbID, _ := srv.SpawnExperienceOrb(10.5, 65.2, 10.5, 5)
	for i := 0; i < 5; i++ {
		srv.TickExperienceOrbs()
	}
	waterEnt := srv.entities.Get(waterOrbID)
	if waterEnt == nil || waterEnt.Y <= 65.2 {
		t.Fatalf("expected water orb to float upward, got %+v", waterEnt)
	}

	// 2. Spectator player must NOT attract or pick up orbs.
	spec := addXPTrialPerfPlayer(t, srv, "SpecWatcher", 30.5, 65.0, 30.5)
	spec.mu.Lock()
	spec.gameMode = GameModeSpectator
	spec.mu.Unlock()
	for x := 28; x <= 34; x++ {
		for z := 28; z <= 34; z++ {
			cache.SetBlock(x, 64, z, world.StateStone)
		}
	}
	specOrbID, _ := srv.SpawnExperienceOrb(33.5, 65.0, 30.5, 11)
	for i := 0; i < 20; i++ {
		srv.TickExperienceOrbs()
	}
	specEnt := srv.entities.Get(specOrbID)
	if specEnt == nil || math.Abs(specEnt.X-33.5) > 1e-3 {
		t.Fatalf("expected spectator to NOT attract orb, got %+v", specEnt)
	}

	// 3. External entity removal heals activeCount back to 0 cleanly on next tick.
	srv.entities.Remove(waterOrbID)
	srv.entities.Remove(specOrbID)
	srv.TickExperienceOrbs()
	if orbs := srv.xpOrbState(); orbs.activeCount.Load() != 0 {
		t.Fatalf("expected activeCount to heal to 0 after external removal, got %d", orbs.activeCount.Load())
	}
}

func TestTrialVaultPlayerMoveAndPeriodicAutoDiscoveryParity(t *testing.T) {
	srv, cache := newXPTrialPerfServer(t)

	p := addXPTrialPerfPlayer(t, srv, "AutoDiscoverer", 10.5, 65.0, 10.5)
	// First tick registers player scan position at (10, 65, 10).
	srv.TickTrialSpawnersAndVaults()

	// Place a vault 2 blocks away via raw SetBlock (without calling EnsureVaultAt).
	vx, vy, vz := 12, 65, 10
	cache.SetBlock(vx, vy, vz, MakeVaultBlockState(VaultStateInactive, "north", false))

	// Moving player 1 block triggers immediate discovery on the very next tick.
	srv.SetPlayerTransform(p, 11.5, 65.0, 10.5, 0, 0, true)
	srv.TickTrialSpawnersAndVaults()
	vs, _, _, ok := ParseVaultBlockState(cache.GetBlock(vx, vy, vz))
	if !ok || vs != VaultStateActive {
		t.Fatalf("expected immediate auto-discovery on player move: state=%q (ok=%v), want active", vs, ok)
	}

	// Place a second vault while player stands completely still -> discovered within rescan interval.
	v2x, v2y, v2z := 10, 65, 12
	cache.SetBlock(v2x, v2y, v2z, MakeVaultBlockState(VaultStateInactive, "south", false))
	discovered := false
	for i := 0; i < int(trialVaultVolumeRescanInterval)+2; i++ {
		srv.TickTrialSpawnersAndVaults()
		st, _, _, ok2 := ParseVaultBlockState(cache.GetBlock(v2x, v2y, v2z))
		if ok2 && st == VaultStateActive {
			discovered = true
			break
		}
	}
	if !discovered {
		t.Fatalf("expected stationary player periodic auto-discovery to activate vault at (%d,%d,%d)", v2x, v2y, v2z)
	}
}

func TestXPTrialVaultConcurrentRace(t *testing.T) {
	srv, cache := newXPTrialPerfServer(t)
	srv.cfg.WorldDir = t.TempDir()
	dim := world.DimensionOverworld

	for x := -4; x <= 32; x++ {
		for z := -4; z <= 32; z++ {
			cache.SetBlock(x, 64, z, world.StateStone)
		}
	}
	// Place trial spawners and vaults.
	for i := 0; i < 4; i++ {
		sx, sy, sz := 4+i*6, 65, 4
		cache.SetBlock(sx, sy, sz, MakeTrialSpawnerBlockState(TrialSpawnerStateWaitingForPlayers, false))
		_ = srv.EnsureTrialSpawnerAt(dim, sx, sy, sz)

		vx, vy, vz := 4+i*6, 65, 8
		cache.SetBlock(vx, vy, vz, MakeVaultBlockState(VaultStateInactive, "north", i%2 == 1))
		_ = srv.EnsureVaultAt(dim, vx, vy, vz)
	}

	basePlayer := addXPTrialPerfPlayer(t, srv, "RaceBase", 6.5, 65.0, 6.5)

	var wg sync.WaitGroup
	// 1. Concurrent XP ticks + spawns + merges + pickups.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			srv.SpawnExperienceOrbs(6.5+float64(i%3), 65.0, 6.5, 15)
			srv.TickExperienceOrbs()
			if i%5 == 0 {
				srv.MergeNearbyExperienceOrbsInDimension(dim)
			}
			if i%7 == 0 {
				srv.PickupNearbyExperienceOrbs(basePlayer)
			}
		}
	}()

	// 2. Concurrent Trial Spawner / Vault ticks.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			srv.TickTrialSpawnersAndVaults()
			if i%10 == 0 {
				_ = srv.SaveTrialSpawnersAndVaults()
			}
		}
	}()

	// 3. Concurrent player joins, movement, effects, vault interactions, and disconnects.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			name := fmt.Sprintf("RaceJoiner%d", i)
			sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
				return nil
			})
			if err != nil {
				continue
			}
			srv.SetPlayerTransform(sess, 4.5+float64(i%4)*6, 65.0, 8.5, 0, 0, true)
			sess.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack(ItemTrialKey, 1))
			_, _ = srv.InteractWithVault(sess, dim, 4+(i%4)*6, 65, 8, HandMain)
			if i%4 == 0 {
				srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectBadOmen, 600, 0))
			}
			_ = srv.AddPlayerExperience(sess, 12)
			srv.UnregisterPlayer(sess)
		}
	}()

	// 4. Concurrent mob defeat notifications and snapshot reads.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			sp := srv.EnsureTrialSpawnerAt(dim, 4+(i%4)*6, 65, 4)
			if sp != nil && len(sp.CurrentMobs) > 0 {
				srv.NotifyTrialSpawnerMobDefeated(dim, sp.X, sp.Y, sp.Z, sp.CurrentMobs[0])
			}
			_ = srv.EnsureVaultAt(dim, 4+(i%4)*6, 65, 8)
		}
	}()

	wg.Wait()
}
