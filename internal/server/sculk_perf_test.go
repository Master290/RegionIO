package server

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"testing"

	"regionio/internal/world"
)

func newSculkPerfServer(tb testing.TB) (*Server, *world.Cache) {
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
	return srv, srv.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
}

func sculkPerfBlockState(tb testing.TB, name string) uint16 {
	tb.Helper()
	st, ok := world.BlockStateIDByProperties(name, nil)
	if !ok {
		tb.Fatalf("BlockStateIDByProperties(%q) failed", name)
	}
	return st
}

func BenchmarkTickSculkIdle(b *testing.B) {
	for _, count := range []int{100} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newSculkPerfServer(b)
			dim := world.DimensionOverworld

			// Register a few players to include tickPlayerWardenTrackers in 20-TPS cost.
			for p := 0; p < 8; p++ {
				var u [16]byte
				u[0] = byte(p + 1)
				sess, err := srv.RegisterPlayer(Profile{
					UUID: u,
					Name: fmt.Sprintf("IdlePlayer%d", p),
				}, nil)
				if err != nil {
					b.Fatalf("RegisterPlayer: %v", err)
				}
				srv.SetPlayerTransform(sess, float64(p*10), 65.0, 10.5, 0, 0, true)
			}

			sensorState := SculkSensorBlockState(SculkSensorPhaseInactive, 0, false)
			calState := CalibratedSculkSensorBlockState("south", SculkSensorPhaseInactive, 0, false)
			shriekerState := SculkShriekerBlockState(true, false, false)
			catalystState := SculkCatalystBlockState(false)

			for i := 0; i < count; i++ {
				x := 10 + (i%10)*4
				z := 10 + (i/10)*4
				y := 65
				switch i % 4 {
				case 0:
					cache.SetBlock(x, y, z, sensorState)
					srv.OnSculkBlockPlaced(dim, x, y, z, sensorState)
				case 1:
					cache.SetBlock(x, y, z, calState)
					srv.OnSculkBlockPlaced(dim, x, y, z, calState)
				case 2:
					cache.SetBlock(x, y, z, shriekerState)
					srv.OnSculkBlockPlaced(dim, x, y, z, shriekerState)
				case 3:
					cache.SetBlock(x, y, z, catalystState)
					srv.OnSculkBlockPlaced(dim, x, y, z, catalystState)
				}
			}

			// Warm up once so initial sync / disk check is complete.
			srv.TickSculk()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickSculk()
			}
		})
	}
}

func BenchmarkTickSculkActiveSensors(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newSculkPerfServer(b)
			dim := world.DimensionOverworld

			stone := sculkPerfBlockState(b, "minecraft:stone")
			sensorInactive := SculkSensorBlockState(SculkSensorPhaseInactive, 0, false)
			calInactive := CalibratedSculkSensorBlockState("south", SculkSensorPhaseInactive, 0, false)

			type sensorPos struct {
				x, y, z    int
				calibrated bool
			}
			positions := make([]sensorPos, 0, count)
			for i := 0; i < count; i++ {
				x := 20 + (i%8)*4
				z := 20 + (i/8)*4
				y := 65
				cache.SetBlock(x, y-1, z, stone)
				cal := i%2 == 1
				st := sensorInactive
				if cal {
					st = calInactive
				}
				cache.SetBlock(x, y, z, st)
				srv.OnSculkBlockPlaced(dim, x, y, z, st)
				positions = append(positions, sensorPos{x: x, y: y, z: z, calibrated: cal})
			}

			// Put all sensors into active/traveling phases by stepping on them or setting active phase.
			rearm := func() {
				st := srv.sculkState()
				st.mu.Lock()
				for idx, p := range positions {
					key := makeBrewingKey(dim, p.x, p.y, p.z)
					be := st.sensors[key]
					if be == nil {
						continue
					}
					if idx%3 == 0 {
						// In-flight vibration traveling 5 ticks.
						be.Phase = SculkSensorPhaseInactive
						be.PhaseTicks = 0
						be.Power = 0
						be.Listener.Current = &world.VibrationInfoData{
							GameEvent: GameEventBlockPlace,
							Distance:  5.0,
							Pos:       [3]float64{float64(p.x) + 0.5, float64(p.y) + 0.5, float64(p.z) + 5.5},
						}
						be.Listener.TravelTimeInTicks = 5
						be.Pending = nil
					} else {
						be.Phase = SculkSensorPhaseActive
						if p.calibrated {
							be.PhaseTicks = CalibratedSculkSensorActiveTicks
						} else {
							be.PhaseTicks = SculkSensorActiveTicks
						}
						be.Power = 10
						be.LastVibrationFrequency = 13
						be.Listener.Current = nil
						be.Listener.TravelTimeInTicks = 0
						be.Pending = nil
					}
				}
				st.mu.Unlock()
				for idx, p := range positions {
					if idx%3 == 0 {
						if p.calibrated {
							cache.SetBlock(p.x, p.y, p.z, calInactive)
						} else {
							cache.SetBlock(p.x, p.y, p.z, sensorInactive)
						}
					} else {
						if p.calibrated {
							cache.SetBlock(p.x, p.y, p.z, CalibratedSculkSensorBlockState("south", SculkSensorPhaseActive, 10, false))
						} else {
							cache.SetBlock(p.x, p.y, p.z, SculkSensorBlockState(SculkSensorPhaseActive, 10, false))
						}
					}
				}
			}

			rearm()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%25 == 24 {
					b.StopTimer()
					rearm()
					b.StartTimer()
				}
				srv.TickSculk()
			}
		})
	}
}

func BenchmarkEmitSculkVibration(b *testing.B) {
	for _, count := range []int{64} {
		b.Run(fmt.Sprintf("%dsensors", count), func(b *testing.B) {
			srv, cache := newSculkPerfServer(b)
			dim := world.DimensionOverworld

			sensorInactive := SculkSensorBlockState(SculkSensorPhaseInactive, 0, false)
			calInactive := CalibratedSculkSensorBlockState("south", SculkSensorPhaseInactive, 0, false)
			wool := sculkPerfBlockState(b, "minecraft:white_wool")

			// Place 64 sensors in an 8x8 grid spaced 3 blocks apart around (64, 65, 64),
			// with wool occluding some paths and half being calibrated.
			coords := make([][3]int, 0, count)
			for i := 0; i < count; i++ {
				x := 52 + (i%8)*3
				z := 52 + (i/8)*3
				y := 65
				st := sensorInactive
				if i%2 == 1 {
					st = calInactive
				}
				cache.SetBlock(x, y, z, st)
				srv.OnSculkBlockPlaced(dim, x, y, z, st)
				coords = append(coords, [3]int{x, y, z})
			}
			// Place a wool wall on one side of the emission center (64, 65, 64).
			for dz := -4; dz <= 4; dz++ {
				cache.SetBlock(66, 65, 64+dz, wool)
			}

			// Warm up.
			srv.TickSculk()

			st := srv.sculkState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Clear candidate selectors without allocating so every EmitGameEvent exercises full routing & occlusion.
				if i&3 == 0 {
					st.mu.Lock()
					for _, c := range coords {
						if be := st.sensors[makeBrewingKey(dim, c[0], c[1], c[2])]; be != nil {
							be.Listener.Current = nil
							be.Listener.Selector.StartOver()
							be.Pending = nil
						}
					}
					st.mu.Unlock()
				}
				srv.EmitGameEvent(dim, GameEventBlockPlace, 64.5, 65.5, 64.5, VibrationSource{})
			}
		})
	}
}

func BenchmarkEmitSculkVibrationNoSensorsNearby(b *testing.B) {
	srv, cache := newSculkPerfServer(b)
	dim := world.DimensionOverworld
	// Ensure chunks around (64, 65, 64) are loaded.
	_ = cache.GetBlock(64, 65, 64)
	_ = cache.GetBlock(48, 65, 48)
	_ = cache.GetBlock(80, 65, 80)
	srv.TickSculk()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.EmitGameEvent(dim, GameEventStep, 64.5, 65.0, 64.5, VibrationSource{})
	}
}

func BenchmarkEmitSculkVibrationSneaking(b *testing.B) {
	srv, cache := newSculkPerfServer(b)
	dim := world.DimensionOverworld
	sess, err := srv.RegisterPlayer(Profile{
		UUID: [16]byte{9, 9, 9, 9},
		Name: "SneakBench",
	}, nil)
	if err != nil {
		b.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(sess, 64.5, 65.0, 64.5, 0, 0, true)

	// Place a sensor 5 blocks away.
	st := SculkSensorBlockState(SculkSensorPhaseInactive, 0, false)
	cache.SetBlock(64, 65, 69, st)
	srv.OnSculkBlockPlaced(dim, 64, 65, 69, st)
	srv.TickSculk()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.EmitGameEvent(dim, GameEventStep, 64.5, 65.0, 64.5, VibrationSource{
			Player:   sess,
			Sneaking: true,
		})
	}
}

func BenchmarkTickSculkActiveShriekers(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newSculkPerfServer(b)
			dim := world.DimensionOverworld
			shActive := SculkShriekerBlockState(true, true, false)
			coords := make([][3]int, 0, count)
			for i := 0; i < count; i++ {
				x := 20 + (i%4)*6
				z := 20 + (i/4)*6
				y := 65
				cache.SetBlock(x, y, z, shActive)
				srv.OnSculkBlockPlaced(dim, x, y, z, shActive)
				coords = append(coords, [3]int{x, y, z})
			}
			rearm := func() {
				st := srv.sculkState()
				st.mu.Lock()
				for _, c := range coords {
					if be := st.shriekers[makeBrewingKey(dim, c[0], c[1], c[2])]; be != nil {
						be.ShriekingTicks = SculkShriekerDurationTicks
						be.WarningLevel = 1
					}
				}
				st.mu.Unlock()
			}
			rearm()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%40 == 39 {
					b.StopTimer()
					rearm()
					b.StartTimer()
				}
				srv.TickSculk()
			}
		})
	}
}

func BenchmarkEmitSculkTendrilsClicking(b *testing.B) {
	srv, cache := newSculkPerfServer(b)
	dim := world.DimensionOverworld
	sess, err := srv.RegisterPlayer(Profile{
		UUID: [16]byte{8, 8, 8, 8},
		Name: "TendrilsBench",
	}, nil)
	if err != nil {
		b.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(sess, GameModeSurvival)
	srv.SetPlayerTransform(sess, 64.5, 65.0, 64.5, 0, 0, true)

	shInactive := SculkShriekerBlockState(true, false, false)
	coords := [][3]int{{64, 65, 68}, {68, 65, 64}, {60, 65, 64}, {64, 65, 60}}
	for _, c := range coords {
		cache.SetBlock(c[0], c[1], c[2], shInactive)
		srv.OnSculkBlockPlaced(dim, c[0], c[1], c[2], shInactive)
	}
	srv.TickSculk()

	st := srv.sculkState()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i&3 == 0 {
			st.mu.Lock()
			for _, c := range coords {
				if be := st.shriekers[makeBrewingKey(dim, c[0], c[1], c[2])]; be != nil {
					be.Listener.Current = nil
					be.Listener.Selector.StartOver()
				}
			}
			st.mu.Unlock()
		}
		srv.EmitGameEvent(dim, GameEventSculkSensorTendrilsClicking, 64.5, 65.5, 64.5, VibrationSource{
			Player: sess,
		})
	}
}

func TestSculkFastLookupTablesExhaustiveParity(t *testing.T) {
	// Exhaustive 65,536-state parity between fast server tables and world package.
	for id := 0; id < 65536; id++ {
		st := uint16(id)

		p1, pw1, wl1, cal1, f1, ok1 := ParseSculkSensorState(st)
		p2, pw2, wl2, cal2, f2, ok2 := world.ParseSculkSensorState(st)
		if p1 != p2 || pw1 != pw2 || wl1 != wl2 || cal1 != cal2 || f1 != f2 || ok1 != ok2 {
			t.Fatalf("ParseSculkSensorState(%d) = (%q,%d,%v,%v,%q,%v), want (%q,%d,%v,%v,%q,%v)",
				st, p1, pw1, wl1, cal1, f1, ok1, p2, pw2, wl2, cal2, f2, ok2)
		}
		if IsSculkSensorBlock(st) != world.IsSculkSensorBlock(st) {
			t.Fatalf("IsSculkSensorBlock(%d) mismatch", st)
		}
		if IsCalibratedSculkSensorBlock(st) != world.IsCalibratedSculkSensorBlock(st) {
			t.Fatalf("IsCalibratedSculkSensorBlock(%d) mismatch", st)
		}

		cs1, sh1, swl1, sok1 := ParseSculkShriekerState(st)
		cs2, sh2, swl2, sok2 := world.ParseSculkShriekerState(st)
		if cs1 != cs2 || sh1 != sh2 || swl1 != swl2 || sok1 != sok2 {
			t.Fatalf("ParseSculkShriekerState(%d) = (%v,%v,%v,%v), want (%v,%v,%v,%v)",
				st, cs1, sh1, swl1, sok1, cs2, sh2, swl2, sok2)
		}
		if IsSculkShriekerBlock(st) != world.IsSculkShriekerBlock(st) {
			t.Fatalf("IsSculkShriekerBlock(%d) mismatch", st)
		}
		if IsWoolBlock(st) != world.IsWoolBlock(st) {
			t.Fatalf("IsWoolBlock(%d) = %v, want %v", st, IsWoolBlock(st), world.IsWoolBlock(st))
		}
		if IsWoolOrCarpetBlock(st) != world.IsWoolOrCarpetBlock(st) {
			t.Fatalf("IsWoolOrCarpetBlock(%d) = %v, want %v", st, IsWoolOrCarpetBlock(st), world.IsWoolOrCarpetBlock(st))
		}
	}

	// Exhaustive state-builder parity.
	phases := []string{SculkSensorPhaseInactive, SculkSensorPhaseActive, SculkSensorPhaseCooldown, "", "invalid"}
	facings := []string{"north", "south", "west", "east", "", "up"}
	for _, ph := range phases {
		for pw := -1; pw <= 16; pw++ {
			for _, wl := range []bool{false, true} {
				if got, want := SculkSensorBlockState(ph, pw, wl), world.SculkSensorBlockState(ph, pw, wl); got != want {
					t.Fatalf("SculkSensorBlockState(%q,%d,%v) = %d, want %d", ph, pw, wl, got, want)
				}
				for _, fc := range facings {
					if got, want := CalibratedSculkSensorBlockState(fc, ph, pw, wl), world.CalibratedSculkSensorBlockState(fc, ph, pw, wl); got != want {
						t.Fatalf("CalibratedSculkSensorBlockState(%q,%q,%d,%v) = %d, want %d", fc, ph, pw, wl, got, want)
					}
				}
			}
		}
	}
	for _, cs := range []bool{false, true} {
		for _, sh := range []bool{false, true} {
			for _, wl := range []bool{false, true} {
				if got, want := SculkShriekerBlockState(cs, sh, wl), world.SculkShriekerBlockState(cs, sh, wl); got != want {
					t.Fatalf("SculkShriekerBlockState(%v,%v,%v) = %d, want %d", cs, sh, wl, got, want)
				}
			}
		}
	}

	// Vibration frequency & resonate event parity (including non-canonical inputs).
	events := []string{
		"", "step", "  STEP ", "BLOCK_PLACE", "minecraft:block_place", "minecraft:Block_Place",
		GameEventStep, GameEventSwim, GameEventFlap, GameEventHitGround, GameEventSplash,
		GameEventProjectileLand, GameEventItemInteractStart, GameEventItemInteractFinish,
		GameEventProjectileShoot, GameEventInstrumentPlay, GameEventElytraGlide, GameEventUnequip,
		GameEventEntityAction, GameEventEntityDismount, GameEventEquip, GameEventEntityMount,
		GameEventEntityInteract, GameEventShear, GameEventEntityDamage, GameEventDrink, GameEventEat,
		GameEventContainerClose, GameEventBlockClose, GameEventBlockDeactivate, GameEventBlockDetach,
		GameEventContainerOpen, GameEventBlockOpen, GameEventBlockActivate, GameEventBlockAttach,
		GameEventNoteBlockPlay, GameEventPrimeFuse, GameEventBlockChange, GameEventBlockDestroy,
		GameEventFluidPickup, GameEventBlockPlace, GameEventFluidPlace, GameEventEntityPlace,
		GameEventLightningStrike, GameEventTeleport, GameEventEntityDie, GameEventExplode,
		GameEventShriek, GameEventSculkSensorTendrilsClicking, "minecraft:nonexistent_event",
	}
	for _, ev := range events {
		if got, want := VibrationFrequency(ev), world.VibrationFrequency(ev); got != want {
			t.Fatalf("VibrationFrequency(%q) = %d, want %d", ev, got, want)
		}
	}
	for f := -1; f <= 17; f++ {
		if got, want := ResonateGameEvent(f), world.ResonateGameEvent(f); got != want {
			t.Fatalf("ResonateGameEvent(%d) = %q, want %q", f, got, want)
		}
		if f >= 1 && f <= 15 {
			ev := ResonateGameEvent(f)
			if got, want := VibrationFrequency(ev), world.VibrationFrequency(ev); got != want {
				t.Fatalf("VibrationFrequency(%q) = %d, want %d", ev, got, want)
			}
		}
	}
}

func TestSculkWoolBitsetOcclusionParity(t *testing.T) {
	srv, cache := newSculkPerfServer(t)
	dim := world.DimensionOverworld
	wool := sculkPerfBlockState(t, "minecraft:white_wool")
	redWool := sculkPerfBlockState(t, "minecraft:red_wool")

	// Build wool obstacles spanning chunk boundaries (x=15/16, z=15/16) and section boundary (y=63/64).
	for y := 62; y <= 66; y++ {
		for z := 13; z <= 18; z++ {
			cache.SetBlock(16, y, z, wool)
		}
	}
	// Diagonal pillar and corner wool blocks.
	cache.SetBlock(13, 64, 13, redWool)
	cache.SetBlock(18, 65, 19, wool)
	cache.SetBlock(12, 63, 18, redWool)

	src := [3]float64{14.5, 64.5, 15.5}
	bx, by, bz := int(math.Floor(src[0])), int(math.Floor(src[1])), int(math.Floor(src[2]))
	st := srv.sculkState()
	g := loadSculkSectionGrid(st, dim, cache, bx, by, bz, int(CalibratedSculkSensorRadius))

	checked := 0
	occludedCount := 0
	for dy := -3; dy <= 3; dy++ {
		for dz := -6; dz <= 6; dz++ {
			for dx := -6; dx <= 6; dx++ {
				sx, sy, sz := bx+dx, by+dy, bz+dz
				dstX, dstY, dstZ := float64(sx)+0.5, float64(sy)+0.5, float64(sz)+0.5
				want := cache.IsVibrationOccluded(src[0], src[1], src[2], dstX, dstY, dstZ)

				mode := g.classifyWoolInBox(bx, by, bz, sx, sy, sz)
				var got bool
				switch mode {
				case woolBoxNone:
					got = false
				case woolBoxBitset:
					got = g.isOccludedFast(src[0], src[1], src[2], dstX, dstY, dstZ)
				default:
					got = cache.IsVibrationOccluded(src[0], src[1], src[2], dstX, dstY, dstZ)
				}
				if got != want {
					t.Fatalf("occlusion mismatch for (%d,%d,%d) -> (%d,%d,%d): mode=%d got=%v want=%v",
						bx, by, bz, sx, sy, sz, mode, got, want)
				}
				checked++
				if want {
					occludedCount++
				}
			}
		}
	}
	if checked == 0 || occludedCount == 0 {
		t.Fatalf("expected non-zero occlusion test coverage, checked=%d occluded=%d", checked, occludedCount)
	}

	// Dynamically remove the wool wall and verify immediate cache invalidation & parity.
	for y := 62; y <= 66; y++ {
		for z := 13; z <= 18; z++ {
			cache.SetBlock(16, y, z, world.StateAir)
		}
	}
	g2 := loadSculkSectionGrid(st, dim, cache, bx, by, bz, int(CalibratedSculkSensorRadius))
	mode := g2.classifyWoolInBox(bx, by, bz, 18, 64, 15)
	if mode == woolBoxBitset && g2.isOccludedFast(src[0], src[1], src[2], 18.5, 64.5, 15.5) {
		t.Fatal("expected removed wool wall to immediately clear bitset occlusion")
	}
	if cache.IsVibrationOccluded(src[0], src[1], src[2], 18.5, 64.5, 15.5) {
		t.Fatal("expected world occlusion to be false after wool wall removal")
	}
}

func TestSculkSpatialIndexDynamicPlacementRemovalAndParity(t *testing.T) {
	srv, cache := newSculkPerfServer(t)
	dim := world.DimensionOverworld

	// 1. Emit into an empty area so chunks get indexed as empty.
	if n := srv.EmitGameEvent(dim, GameEventBlockPlace, 32.5, 65.5, 32.5, VibrationSource{}); n != 0 {
		t.Fatalf("empty area scheduled=%d, want 0", n)
	}

	// 2. Place a sensor purely via raw cache.SetBlock (without OnSculkBlockPlaced) -> must be discovered immediately!
	cache.SetBlock(35, 65, 32, SculkSensorBlockState(SculkSensorPhaseInactive, 0, false))
	if n := srv.EmitGameEvent(dim, GameEventBlockPlace, 32.5, 65.5, 32.5, VibrationSource{}); n != 1 {
		t.Fatalf("raw SetBlock sensor not discovered: scheduled=%d, want 1", n)
	}

	// 3. Remove sensor purely via raw cache.SetBlock(air) -> must stop receiving vibrations immediately!
	cache.SetBlock(35, 65, 32, world.StateAir)
	if n := srv.EmitGameEvent(dim, GameEventEat, 32.5, 65.5, 32.5, VibrationSource{}); n != 0 {
		t.Fatalf("removed sensor still received vibration: scheduled=%d, want 0", n)
	}

	// 4. Calibrated sensor at chunk boundary (x=15, z=15) whose north calibration input is in chunk (0, 0) vs (0, -1):
	//    Place calibrated sensor facing south at (15, 65, 0) -> north calibration input is at (15, 65, -1) in adjacent chunk (0, -1)!
	cache.SetBlock(15, 65, 0, CalibratedSculkSensorBlockState("south", SculkSensorPhaseInactive, 0, false))
	// First emit with no calibration input -> accepts freq 13.
	if n := srv.EmitGameEvent(dim, GameEventBlockPlace, 15.5, 65.5, 4.5, VibrationSource{}); n != 1 {
		t.Fatalf("uncalibrated boundary sensor scheduled=%d, want 1", n)
	}
	// Reset selector, then place power=8 redstone wire at (15, 65, -1) in the ADJACENT chunk (sensor chunk frame unchanged!).
	st := srv.sculkState()
	st.mu.Lock()
	if be := st.sensors[makeBrewingKey(dim, 15, 65, 0)]; be != nil {
		be.Listener.Current = nil
		be.Listener.Selector.StartOver()
		be.Pending = nil
	}
	st.mu.Unlock()
	wire8, ok := world.BlockStateIDByProperties("minecraft:redstone_wire", map[string]string{
		"east":  "none",
		"north": "side",
		"power": "8",
		"south": "side",
		"west":  "none",
	})
	if !ok {
		t.Fatal("failed to build redstone_wire power=8")
	}
	cache.SetBlock(15, 65, -1, wire8)
	// Freq 13 must now be rejected, freq 8 accepted!
	if n := srv.EmitGameEvent(dim, GameEventBlockPlace, 15.5, 65.5, 4.5, VibrationSource{}); n != 0 {
		t.Fatalf("cross-chunk calibrated filter failed to reject freq 13: scheduled=%d", n)
	}
	if n := srv.EmitGameEvent(dim, GameEventEat, 15.5, 65.5, 4.5, VibrationSource{}); n != 1 {
		t.Fatalf("cross-chunk calibrated filter failed to accept freq 8: scheduled=%d", n)
	}

	// 5. FindWardenSpawnPosition parity against brute-force sorted selection.
	sx, sy, sz := 96, 65, 96
	stone := sculkPerfBlockState(t, "minecraft:deepslate")
	for dx := -6; dx <= 6; dx++ {
		for dz := -6; dz <= 6; dz++ {
			cache.SetBlock(sx+dx, sy-1, sz+dz, stone)
			cache.SetBlock(sx+dx, sy, sz+dz, world.StateAir)
			cache.SetBlock(sx+dx, sy+1, sz+dz, world.StateAir)
			cache.SetBlock(sx+dx, sy+2, sz+dz, world.StateAir)
		}
	}
	// Block some nearby cells to force tie-breaking.
	cache.SetBlock(sx+1, sy, sz, stone)
	cache.SetBlock(sx-1, sy, sz, stone)
	cache.SetBlock(sx, sy, sz+1, stone)
	cache.SetBlock(sx, sy, sz-1, stone)

	gotX, gotY, gotZ, gotOK := srv.FindWardenSpawnPosition(dim, sx, sy, sz)
	type bruteCand struct {
		x, y, z, dist2 int
	}
	var cands []bruteCand
	for dy := -6; dy <= 6; dy++ {
		y := sy + dy
		if y <= world.MinY || y+3 >= world.MinY+world.WorldHeight {
			continue
		}
		for dz := -5; dz <= 5; dz++ {
			for dx := -5; dx <= 5; dx++ {
				if dx == 0 && dy == 0 && dz == 0 {
					continue
				}
				x, z := sx+dx, sz+dz
				below := cache.GetBlock(x, y-1, z)
				if below == world.StateAir || below == world.StateWater || below == world.StateLava ||
					IsSculkShriekerBlock(below) || world.IsSculkVeinBlock(below) {
					continue
				}
				if isPassableWardenSpawnCell(cache.GetBlock(x, y, z)) &&
					isPassableWardenSpawnCell(cache.GetBlock(x, y+1, z)) &&
					isPassableWardenSpawnCell(cache.GetBlock(x, y+2, z)) {
					cands = append(cands, bruteCand{x: x, y: y, z: z, dist2: dx*dx + dy*dy*2 + dz*dz})
				}
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].dist2 != cands[j].dist2 {
			return cands[i].dist2 < cands[j].dist2
		}
		if cands[i].y != cands[j].y {
			return cands[i].y > cands[j].y
		}
		if cands[i].z != cands[j].z {
			return cands[i].z < cands[j].z
		}
		return cands[i].x < cands[j].x
	})
	if !gotOK || len(cands) == 0 ||
		gotX != float64(cands[0].x)+0.5 || gotY != float64(cands[0].y) || gotZ != float64(cands[0].z)+0.5 {
		t.Fatalf("FindWardenSpawnPosition = (%.1f,%.1f,%.1f,%v), want (%.1f,%.1f,%.1f,true)",
			gotX, gotY, gotZ, gotOK, float64(cands[0].x)+0.5, float64(cands[0].y), float64(cands[0].z)+0.5)
	}

	// 6. PlayerWardenTracker idle -> active -> decay -> idle -> active transition.
	sess, err := srv.RegisterPlayer(Profile{
		UUID: [16]byte{7, 7, 7, 7},
		Name: "TrackerParity",
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	sess.SetPlayerWardenTrackerState(1, 2, WardenWarningDecayTicks-2)
	srv.TickSculk()
	w, cd, _ := sess.PlayerWardenTrackerSnapshot()
	if w != 1 || cd != 1 {
		t.Fatalf("after 1 tick: warn=%d cd=%d, want 1/1", w, cd)
	}
	srv.TickSculk()
	w, cd, since := sess.PlayerWardenTrackerSnapshot()
	if w != 0 || cd != 0 || since != 0 {
		t.Fatalf("after decay tick: warn=%d cd=%d since=%d, want 0/0/0", w, cd, since)
	}
	sess.SetPlayerWarningLevel(2)
	srv.TickSculk()
	w, _, since = sess.PlayerWardenTrackerSnapshot()
	if w != 2 || since != 1 {
		t.Fatalf("after re-arming warning level: warn=%d since=%d, want 2/1", w, since)
	}
}

func TestSculkConcurrentTicksVibrationsAndBlockChangesRace(t *testing.T) {
	srv, cache := newSculkPerfServer(t)
	dim := world.DimensionOverworld

	sess, err := srv.RegisterPlayer(Profile{
		UUID: [16]byte{5, 5, 5, 5},
		Name: "RacePlayer",
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(sess, GameModeSurvival)
	srv.SetPlayerTransform(sess, 64.5, 65.0, 64.5, 0, 0, true)
	srv.SetWardenSummonHook(func(string, float64, float64, float64, int, int, int, *PlayerSession) bool {
		return true
	})

	sensorInactive := SculkSensorBlockState(SculkSensorPhaseInactive, 0, false)
	calInactive := CalibratedSculkSensorBlockState("south", SculkSensorPhaseInactive, 0, false)
	shInactive := SculkShriekerBlockState(true, false, false)
	catIdle := SculkCatalystBlockState(false)
	wool := sculkPerfBlockState(t, "minecraft:white_wool")
	stone := sculkPerfBlockState(t, "minecraft:stone")

	for dx := -6; dx <= 6; dx++ {
		for dz := -6; dz <= 6; dz++ {
			cache.SetBlock(64+dx, 64, 64+dz, stone)
		}
	}
	for i := 0; i < 8; i++ {
		x := 60 + i*2
		st := sensorInactive
		if i%2 == 1 {
			st = calInactive
		}
		cache.SetBlock(x, 65, 62, st)
		srv.OnSculkBlockPlaced(dim, x, 65, 62, st)
	}
	cache.SetBlock(64, 65, 68, shInactive)
	srv.OnSculkBlockPlaced(dim, 64, 65, 68, shInactive)
	cache.SetBlock(60, 64, 68, catIdle)
	srv.OnSculkBlockPlaced(dim, 60, 64, 68, catIdle)

	const iters = 120
	var wg sync.WaitGroup
	wg.Add(4)

	// Worker 1: 20-TPS ticking.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			srv.TickSculk()
		}
	}()

	// Worker 2: concurrent vibrations (normal, sneaking, tendrils_clicking).
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			switch i % 3 {
			case 0:
				srv.EmitGameEvent(dim, GameEventBlockPlace, 64.5, 65.5, 64.5, VibrationSource{Player: sess})
			case 1:
				srv.EmitGameEvent(dim, GameEventStep, 64.5, 65.0, 64.5, VibrationSource{Player: sess, Sneaking: true})
			case 2:
				srv.EmitGameEvent(dim, GameEventSculkSensorTendrilsClicking, 64.5, 65.5, 65.5, VibrationSource{Player: sess})
			}
		}
	}()

	// Worker 3: concurrent block edits (wool occlusion wall, sensor place/break).
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			if i%2 == 0 {
				cache.SetBlock(64, 65, 63, wool)
				cache.SetBlock(66, 65, 66, sensorInactive)
				srv.OnSculkBlockPlaced(dim, 66, 65, 66, sensorInactive)
			} else {
				cache.SetBlock(64, 65, 63, world.StateAir)
				cache.SetBlock(66, 65, 66, world.StateAir)
				srv.OnSculkBlockBroken(dim, 66, 65, 66, sensorInactive)
			}
		}
	}()

	// Worker 4: concurrent step-on, comparator queries, frequency updates, and catalyst deaths.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			_ = srv.SculkSensorComparatorSignalAt(dim, 60, 65, 62)
			_ = srv.SculkSensorLastFrequency(dim, 60, 65, 62)
			if i%10 == 0 {
				srv.StepOnSculkSensor(sess, sess.EntityID, 62, 65, 62, false)
				srv.StepOnSculkShrieker(sess, 64, 65, 68)
				srv.SetSculkSensorLastFrequency(dim, 60, 65, 62, (i%15)+1)
				srv.TriggerSculkCatalystOnMobDeath(dim, 61.5, 65.0, 68.5, 10, sess)
			}
		}
	}()

	wg.Wait()
}
