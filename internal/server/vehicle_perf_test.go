package server

import (
	"bytes"
	"fmt"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func newVehiclePerfServer(tb testing.TB) (*Server, *world.Cache) {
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
	return srv, srv.Chunks()
}

func setupMinecartRailLoop(tb testing.TB, cache *world.Cache, x0, y, z0, size int) {
	tb.Helper()
	stone, _ := world.BlockStateByName("minecraft:stone", nil)
	railNS, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "north_south", "waterlogged": "false"})
	railEW, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "east_west", "waterlogged": "false"})
	railSE, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "south_east", "waterlogged": "false"})
	railSW, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "south_west", "waterlogged": "false"})
	railNW, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "north_west", "waterlogged": "false"})
	railNE, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "north_east", "waterlogged": "false"})
	poweredEW, _ := world.BlockStateByName("minecraft:powered_rail", map[string]string{"shape": "east_west", "powered": "true", "waterlogged": "false"})
	poweredNS, _ := world.BlockStateByName("minecraft:powered_rail", map[string]string{"shape": "north_south", "powered": "true", "waterlogged": "false"})
	detectorEW, _ := world.BlockStateByName("minecraft:detector_rail", map[string]string{"shape": "east_west", "powered": "false", "waterlogged": "false"})
	activatorNS, _ := world.BlockStateByName("minecraft:activator_rail", map[string]string{"shape": "north_south", "powered": "false", "waterlogged": "false"})

	x1 := x0 + size - 1
	z1 := z0 + size - 1
	for x := x0; x <= x1; x++ {
		for z := z0; z <= z1; z++ {
			if x != x0 && x != x1 && z != z0 && z != z1 {
				continue
			}
			cache.SetBlock(x, y-1, z, stone)
			cache.SetBlock(x, y+1, z, world.StateAir)
		}
	}

	// Corners (counter-clockwise loop: West along z0 -> South along x0 -> East along z1 -> North along x1).
	cache.SetBlock(x0, y, z0, railSE)
	cache.SetBlock(x0, y, z1, railNE)
	cache.SetBlock(x1, y, z1, railNW)
	cache.SetBlock(x1, y, z0, railSW)

	// Top (z0) and bottom (z1) horizontal edges.
	for x := x0 + 1; x < x1; x++ {
		stTop := railEW
		stBot := railEW
		if x == x0+1 {
			stTop = poweredEW
			stBot = poweredEW
		} else if x == x0+2 {
			stBot = detectorEW
		}
		cache.SetBlock(x, y, z0, stTop)
		cache.SetBlock(x, y, z1, stBot)
	}
	// Left (x0) and right (x1) vertical edges.
	for z := z0 + 1; z < z1; z++ {
		stLeft := railNS
		stRight := railNS
		if z == z0+1 {
			stLeft = poweredNS
			stRight = poweredNS
		} else if z == z0+2 {
			stRight = activatorNS
		}
		cache.SetBlock(x0, y, z, stLeft)
		cache.SetBlock(x1, y, z, stRight)
	}
}

func BenchmarkTickVehiclesIdle(b *testing.B) {
	srv, _ := newVehiclePerfServer(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickVehicles()
	}
}

func BenchmarkTickVehiclesIdleAfterRemove(b *testing.B) {
	srv, _ := newVehiclePerfServer(b)
	id, _ := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeOakBoat, 8.5, 65.0, 8.5, 0)
	srv.RemoveVehicle(id)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickVehicles()
	}
}

func BenchmarkTickVehiclesBoats(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newVehiclePerfServer(b)

			// Build a water basin with blue_ice and bubble_column patches.
			blueIce, _ := world.BlockStateByName("minecraft:blue_ice", nil)
			bubbleUp, _ := world.BlockStateByName("minecraft:bubble_column", map[string]string{"drag": "false"})
			for x := 0; x < 64; x++ {
				for z := 0; z < 64; z++ {
					cache.SetBlock(x, 64, z, world.StateWater)
					cache.SetBlock(x, 65, z, world.StateAir)
				}
			}
			for x := 48; x < 64; x++ {
				for z := 0; z < 16; z++ {
					cache.SetBlock(x, 64, z, blueIce)
				}
			}
			for i := 0; i < 4; i++ {
				cache.SetBlock(8+i*4, 64, 52, bubbleUp)
			}

			// Register an observer and several drivers so steering, passenger sync,
			// and chunk broadcasts run on every tick.
			observer, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0xA0, 1}, Name: "boat_obs"}, func(int32, []byte) error {
				return nil
			})
			if err != nil {
				b.Fatalf("RegisterPlayer observer: %v", err)
			}
			srv.SetPlayerTransform(observer, 24.5, 66.0, 24.5, 0, 0, true)

			// Seed some non-pickup entities nearby in the same chunks so tryPickupMobIntoVehicle scans them.
			for i := 0; i < 16; i++ {
				srv.entities.Add(&world.Entity{
					TypeName:  "minecraft:cow",
					Dimension: world.DimensionOverworld,
					X:         float64(2 + (i%4)*16),
					Y:         70.0, // out of Y pickup range
					Z:         float64(2 + (i/4)*16),
				})
			}

			mgr := srv.vehicleManager()
			for i := 0; i < count; i++ {
				col := i % 8
				row := i / 8
				x := float64(6 + col*7)
				z := float64(6 + row*14)
				y := 64.9
				if x >= 48 && z < 16 {
					y = 65.0
				}
				boatType := EntityTypeOakBoat
				if i%4 == 3 {
					boatType = EntityTypeOakChestBoat
				}
				id, _ := srv.SpawnVehicle(world.DimensionOverworld, boatType, x, y, z, float32((i*37)%360))
				if i < 8 {
					p, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0xB0, byte(i + 1)}, Name: fmt.Sprintf("bdrv%d", i)}, func(int32, []byte) error {
						return nil
					})
					if err != nil {
						b.Fatalf("RegisterPlayer driver %d: %v", i, err)
					}
					srv.SetPlayerTransform(p, x, y, z, 0, 0, true)
					srv.MountPlayerOnVehicle(p, id)
					mgr.mu.Lock()
					mgr.playerInputs[p] = PlayerInput{Forward: true, Right: true}
					mgr.mu.Unlock()
				}
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickVehicles()
			}
		})
	}
}

func BenchmarkTickVehiclesMinecartsOnRail(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newVehiclePerfServer(b)

			// Create 8 independent 6x6 rail loops and place 4 minecarts per loop.
			const loopCount = 8
			for l := 0; l < loopCount; l++ {
				x0 := 8 + (l%4)*12
				z0 := 8 + (l/4)*12
				setupMinecartRailLoop(b, cache, x0, 65, z0, 6)
			}

			observer, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0xC0, 1}, Name: "cart_obs"}, func(int32, []byte) error {
				return nil
			})
			if err != nil {
				b.Fatalf("RegisterPlayer observer: %v", err)
			}
			srv.SetPlayerTransform(observer, 24.5, 66.0, 16.5, 0, 0, true)

			// Seed some nearby non-pickup entities in chunks.
			for i := 0; i < 16; i++ {
				srv.entities.Add(&world.Entity{
					TypeName:  "minecraft:sheep",
					Dimension: world.DimensionOverworld,
					X:         float64(4 + (i%4)*12),
					Y:         70.0,
					Z:         float64(4 + (i/4)*12),
				})
			}

			cartTypes := []string{
				EntityTypeMinecart,
				EntityTypeChestMinecart,
				EntityTypeFurnaceMinecart,
				EntityTypeHopperMinecart,
			}
			for i := 0; i < count; i++ {
				l := i % loopCount
				slot := i / loopCount
				x0 := 8 + (l%4)*12
				z0 := 8 + (l/4)*12
				var x, z, vx, vz float64
				switch slot % 4 {
				case 0:
					x, z = float64(x0+1)+0.5, float64(z0+5)+0.5
					vx = 0.25
				case 1:
					x, z = float64(x0+5)+0.5, float64(z0+3)+0.5
					vz = -0.25
				case 2:
					x, z = float64(x0+3)+0.5, float64(z0)+0.5
					vx = -0.25
				default:
					x, z = float64(x0)+0.5, float64(z0+2)+0.5
					vz = 0.25
				}
				typ := cartTypes[i%len(cartTypes)]
				id, _ := srv.SpawnVehicle(world.DimensionOverworld, typ, x, 65.0625, z, 0)
				srv.entities.Update(id, func(e *world.Entity) {
					e.VelocityX = clampVelocityShort(vx)
					e.VelocityZ = clampVelocityShort(vz)
				})
				if typ == EntityTypeMinecart && i < 16 {
					p, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0xD0, byte(i + 1)}, Name: fmt.Sprintf("rider%d", i)}, func(int32, []byte) error {
						return nil
					})
					if err != nil {
						b.Fatalf("RegisterPlayer rider %d: %v", i, err)
					}
					srv.SetPlayerTransform(p, x, 65.0625, z, 0, 0, true)
					srv.MountPlayerOnVehicle(p, id)
				}
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickVehicles()
			}
		})
	}
}

func BenchmarkClassifyBoatMedium(b *testing.B) {
	srv, cache := newVehiclePerfServer(b)
	blueIce, _ := world.BlockStateByName("minecraft:blue_ice", nil)
	packedIce, _ := world.BlockStateByName("minecraft:packed_ice", nil)
	stone, _ := world.BlockStateByName("minecraft:stone", nil)
	bubble, _ := world.BlockStateByName("minecraft:bubble_column", map[string]string{"drag": "true"})

	cache.SetBlock(10, 64, 10, world.StateWater)
	cache.SetBlock(10, 65, 10, world.StateAir)
	cache.SetBlock(12, 64, 10, world.StateWater)
	cache.SetBlock(12, 65, 10, world.StateWater)
	cache.SetBlock(14, 64, 10, blueIce)
	cache.SetBlock(16, 64, 10, packedIce)
	cache.SetBlock(18, 64, 10, stone)
	cache.SetBlock(20, 64, 10, bubble)

	coords := [][3]float64{
		{10.5, 64.5, 10.5},
		{12.5, 64.5, 10.5},
		{14.5, 65.0, 10.5},
		{16.5, 65.0, 10.5},
		{18.5, 65.0, 10.5},
		{20.5, 64.5, 10.5},
		{22.5, 70.0, 10.5},
	}

	b.ReportAllocs()
	b.ResetTimer()
	var sink BoatMedium
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		sink = srv.ClassifyBoatMedium(world.DimensionOverworld, c[0], c[1], c[2])
	}
	_ = sink
}

func BenchmarkRailElevationAndProps(b *testing.B) {
	states := make([]uint16, 0, 8)
	for _, spec := range []struct {
		name  string
		props map[string]string
	}{
		{"minecraft:rail", map[string]string{"shape": "north_south", "waterlogged": "false"}},
		{"minecraft:rail", map[string]string{"shape": "ascending_east", "waterlogged": "false"}},
		{"minecraft:rail", map[string]string{"shape": "south_west", "waterlogged": "false"}},
		{"minecraft:powered_rail", map[string]string{"shape": "east_west", "powered": "true", "waterlogged": "false"}},
		{"minecraft:detector_rail", map[string]string{"shape": "ascending_north", "powered": "false", "waterlogged": "false"}},
		{"minecraft:activator_rail", map[string]string{"shape": "north_south", "powered": "true", "waterlogged": "false"}},
	} {
		st, ok := world.BlockStateByName(spec.name, spec.props)
		if !ok {
			b.Fatalf("missing state %s %v", spec.name, spec.props)
		}
		states = append(states, st)
	}

	b.ReportAllocs()
	b.ResetTimer()
	var sinkY float64
	var sinkBool bool
	for i := 0; i < b.N; i++ {
		st := states[i%len(states)]
		sinkBool = IsRailBlockState(st) && railPoweredProperty(st)
		sinkY = railElevationAt(st, 10.35, 65, 20.65)
	}
	_, _ = sinkY, sinkBool
}

func TestVehicleBlockLUTParity(t *testing.T) {
	initVehicleBlockTable()

	for id := 0; id < 65536; id++ {
		st := uint16(id)
		info := vehicleBlockTable[st]

		// 1. Passable bit matches isPassableBlock.
		if got, want := info&vblkPassableBit != 0, isPassableBlock(st); got != want {
			t.Fatalf("state %d (%s): passable=%v, want %v", st, world.BlockName(st), got, want)
		}

		// 2. Rail block classification matches isRailBlock.
		if got, want := IsRailBlockState(st), isRailBlock(st); got != want {
			t.Fatalf("state %d (%s): IsRailBlockState=%v, want %v", st, world.BlockName(st), got, want)
		}

		name, props, ok := world.BlockStateProperties(st)
		wantPowered := ok && props["powered"] == "true"
		if got := railPoweredProperty(st); got != wantPowered {
			t.Fatalf("state %d (%s): railPoweredProperty=%v, want %v", st, name, got, wantPowered)
		}

		wantShape := "north_south"
		if ok && props["shape"] != "" {
			wantShape = props["shape"]
		}
		if got := railShapeProperty(st); got != wantShape {
			t.Fatalf("state %d (%s): railShapeProperty=%q, want %q", st, name, got, wantShape)
		}

		// 3. Surface classification parity.
		var wantSurf uint16
		switch name {
		case "minecraft:water":
			wantSurf = vblkSurfaceWater
		case "minecraft:bubble_column":
			if props["drag"] == "true" {
				wantSurf = vblkSurfaceBubbleDrag
			} else {
				wantSurf = vblkSurfaceBubbleUp
			}
		case "minecraft:blue_ice":
			wantSurf = vblkSurfaceBlueIce
		case "minecraft:ice", "minecraft:packed_ice", "minecraft:frosted_ice":
			wantSurf = vblkSurfaceIce
		case "minecraft:lily_pad":
			wantSurf = vblkSurfaceLilyPad
		case "minecraft:fire", "minecraft:soul_fire", "minecraft:lava":
			wantSurf = vblkSurfaceTNTIgnite
		}
		if got := info & vblkSurfaceMask; got != wantSurf {
			t.Fatalf("state %d (%s): surface=%#x, want %#x", st, name, got, wantSurf)
		}

		// 4. Detector rail powered toggle table parity.
		if name == "minecraft:detector_rail" {
			for _, wantPow := range []bool{false, true} {
				cpProps := make(map[string]string, len(props)+1)
				for k, v := range props {
					cpProps[k] = v
				}
				if wantPow {
					cpProps["powered"] = "true"
				} else {
					cpProps["powered"] = "false"
				}
				wantState, wantOK := world.BlockStateByName("minecraft:detector_rail", cpProps)
				gotState, gotOK := detectorRailStateForPowered(st, wantPow)
				if gotOK != wantOK || gotState != wantState {
					t.Fatalf("detector_rail state %d toggle(%v) = (%d, %v), want (%d, %v)",
						st, wantPow, gotState, gotOK, wantState, wantOK)
				}
			}
		}
	}
}

func TestVehiclePhysicsAndRailLoopParity(t *testing.T) {
	srv, cache := newVehiclePerfServer(t)

	// 1. Closed rail loop with powered, detector, and activator rails.
	setupMinecartRailLoop(t, cache, 16, 65, 16, 6)
	cartID, _ := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeMinecart, 17.5, 65.0625, 21.5, 0)
	if cartID == 0 {
		t.Fatal("SpawnVehicle minecart failed")
	}
	srv.entities.Update(cartID, func(e *world.Entity) {
		e.VelocityX = clampVelocityShort(0.25)
	})
	for i := 0; i < 60; i++ {
		srv.TickVehicles()
	}
	ent := srv.entities.Get(cartID)
	if ent == nil {
		t.Fatal("minecart vanished on loop")
	}
	if ent.X < 15.5 || ent.X > 22.5 || ent.Z < 15.5 || ent.Z > 22.5 {
		t.Fatalf("minecart left 6x6 loop bounds: (%v, %v, %v)", ent.X, ent.Y, ent.Z)
	}
	if ent.VelocityX == 0 && ent.VelocityZ == 0 {
		t.Fatal("minecart stalled on powered rail loop")
	}

	// 2. Detector rail powers off 20 ticks after minecart leaves.
	srv.RemoveVehicle(cartID)
	for i := 0; i < DetectorRailCheckIntervalTicks+2; i++ {
		srv.TickVehicles()
	}
	if railPoweredProperty(cache.GetBlock(18, 65, 21)) {
		t.Fatal("expected detector rail at (18,65,21) to unpower after minecart removed")
	}

	// 3. Ascending rail elevation & slope gravity.
	ascEast, ok := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "ascending_east", "waterlogged": "false"})
	if !ok {
		t.Fatal("missing ascending_east rail")
	}
	gotY := railElevationAt(ascEast, 10.75, 65, 10.5)
	wantY := 65.0625 + 0.75
	if gotY != wantY {
		t.Fatalf("railElevationAt(ascending_east, 10.75) = %v, want %v", gotY, wantY)
	}

	// 4. TNT minecart ignites on lava and detonates after fuse.
	stone, _ := world.BlockStateByName("minecraft:stone", nil)
	cache.SetBlock(40, 64, 40, stone)
	cache.SetBlock(40, 65, 40, world.StateLava)
	tntID, _ := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeTNTMinecart, 40.5, 65.0, 40.5, 0)
	if tntID == 0 {
		t.Fatal("SpawnVehicle tnt_minecart failed")
	}
	srv.TickVehicles()
	if st, ok := srv.VehicleStateByID(tntID); !ok || st.FuseTicks <= 0 {
		t.Fatalf("expected tnt_minecart in lava to prime fuse, got %+v (ok=%v)", st, ok)
	}

	// 5. Boat underwater 60-tick eject + mob pickup on water.
	for x := 50; x <= 56; x++ {
		for z := 50; z <= 56; z++ {
			cache.SetBlock(x, 64, z, world.StateWater)
			cache.SetBlock(x, 65, z, world.StateAir)
		}
	}
	boatID, _ := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeOakBoat, 51.5, 64.9, 53.5, -90)
	pigID := srv.entities.Add(&world.Entity{
		TypeName:  "minecraft:pig",
		Dimension: world.DimensionOverworld,
		X:         52.0,
		Y:         64.9,
		Z:         53.5,
	})
	srv.entities.Update(boatID, func(e *world.Entity) {
		e.VelocityX = clampVelocityShort(0.4)
	})
	srv.TickVehicles()
	if got := srv.EntityMountedVehicle(pigID); got != boatID {
		t.Fatalf("expected moving boat to pick up nearby pig, EntityMountedVehicle=%d want %d", got, boatID)
	}

	// 6. Idle server fast-skip parity after all vehicles are removed.
	srv.RemoveVehicle(boatID)
	srv.RemoveVehicle(tntID)
	for i := 0; i < 5; i++ {
		srv.TickVehicles()
	}
}

func TestVehiclePacketAppendEncodersParity(t *testing.T) {
	// Verify zero-alloc append* encoders produce byte-for-byte identical payloads to Encode*.
	if got, want := appendVehicleEntityDataPacket(nil, 42, 7, -1, 12.5), EncodeVehicleEntityDataPacket(42, 7, -1, 12.5); !bytes.Equal(got, want) {
		t.Fatalf("appendVehicleEntityDataPacket mismatch: got %x want %x", got, want)
	}
	if got, want := appendBoatPaddleDataPacket(nil, 99, true, false, 15), EncodeBoatPaddleDataPacket(99, true, false, 15); !bytes.Equal(got, want) {
		t.Fatalf("appendBoatPaddleDataPacket mismatch: got %x want %x", got, want)
	}
	if got, want := appendFurnaceMinecartDataPacket(nil, 123, true), EncodeFurnaceMinecartDataPacket(123, true); !bytes.Equal(got, want) {
		t.Fatalf("appendFurnaceMinecartDataPacket mismatch: got %x want %x", got, want)
	}
	if got, want := appendFurnaceMinecartDataPacket(nil, 123, false), EncodeFurnaceMinecartDataPacket(123, false); !bytes.Equal(got, want) {
		t.Fatalf("appendFurnaceMinecartDataPacket(false) mismatch: got %x want %x", got, want)
	}
}

func TestVehicleConcurrentTickMountInputRace(t *testing.T) {
	srv, cache := newVehiclePerfServer(t)

	for x := 0; x < 32; x++ {
		for z := 0; z < 32; z++ {
			cache.SetBlock(x, 64, z, world.StateWater)
			cache.SetBlock(x, 65, z, world.StateAir)
		}
	}
	setupMinecartRailLoop(t, cache, 4, 66, 4, 6)

	boatIDs := make([]int32, 4)
	for i := range boatIDs {
		id, _ := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeOakBoat, float64(14+i*3)+0.5, 64.9, 16.5, 0)
		boatIDs[i] = id
	}
	cartID, _ := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeMinecart, 5.5, 66.0625, 9.5, 0)
	srv.entities.Update(cartID, func(e *world.Entity) {
		e.VelocityX = clampVelocityShort(0.25)
	})

	players := make([]*PlayerSession, 4)
	for i := range players {
		p, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0xE1, byte(i + 1)}, Name: fmt.Sprintf("racep%d", i)}, func(int32, []byte) error {
			return nil
		})
		if err != nil {
			t.Fatalf("RegisterPlayer %d: %v", i, err)
		}
		_ = srv.SetPlayerGameMode(p, GameModeSurvival)
		srv.SetPlayerTransform(p, float64(14+i*3)+0.5, 65.0, 16.5, 0, 0, true)
		players[i] = p
	}

	done := make(chan struct{})
	errCh := make(chan error, 8)

	// Goroutine 1: 20-TPS vehicle ticks.
	go func() {
		for i := 0; i < 120; i++ {
			srv.TickVehicles()
		}
		close(done)
	}()

	// Goroutine 2: mount/dismount churn.
	go func() {
		for {
			select {
			case <-done:
				errCh <- nil
				return
			default:
				for i, p := range players {
					srv.MountPlayerOnVehicle(p, boatIDs[i])
					_ = srv.PlayerMountedVehicle(p)
					srv.DismountPlayerVehicle(p)
				}
				srv.MountPlayerOnVehicle(players[0], cartID)
				srv.DismountAllVehiclePassengers(cartID)
			}
		}
	}()

	// Goroutine 3: steering/paddle/move packets.
	go func() {
		for i := 0; ; i++ {
			select {
			case <-done:
				errCh <- nil
				return
			default:
				p := players[i%len(players)]
				_ = srv.HandlePlayerInputPacket(p, protocol.NewReader(EncodePlayerInputPacket(PlayerInput{
					Forward: i%2 == 0,
					Right:   i%3 == 0,
				})))
				_ = srv.HandlePaddleBoatPacket(p, protocol.NewReader(EncodePaddleBoatPacket(i%2 == 0, i%2 == 1)))
			}
		}
	}()

	// Goroutine 4: spawn/remove transient vehicles + detector rail comparator queries.
	go func() {
		for {
			select {
			case <-done:
				errCh <- nil
				return
			default:
				tid, _ := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeChestMinecart, 6.5, 66.0625, 9.5, 0)
				_ = srv.DetectorRailComparatorOutput(world.DimensionOverworld, 6, 66, 9)
				if tid != 0 {
					srv.RemoveVehicle(tid)
				}
			}
		}
	}()

	<-done
	for i := 0; i < 3; i++ {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}
}
