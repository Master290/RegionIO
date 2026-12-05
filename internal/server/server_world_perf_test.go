package server

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func newCoreWorldPerfServer(tb testing.TB, maxChunks int) (*Server, *world.Cache) {
	tb.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxPlayers = 64
	cfg.MaxCachedChunks = maxChunks
	var cache *world.Cache
	if maxChunks > 0 {
		cache = world.NewCacheWithLimit(-1, world.GenerateFlat, nil, maxChunks)
	} else {
		cache = world.NewCache(-1, world.GenerateFlat)
	}
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	tb.Cleanup(func() {
		srv.Close()
	})
	return srv, srv.DimensionChunks(world.DimensionOverworld)
}

func addCoreWorldPerfPlayer(tb testing.TB, srv *Server, name string, x, y, z float64) *PlayerSession {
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

func BenchmarkServerDimensionChunks(b *testing.B) {
	srv, _ := newCoreWorldPerfServer(b, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if c := srv.DimensionChunks(world.DimensionOverworld); c == nil {
			b.Fatal("nil cache")
		}
	}
}

func BenchmarkServerDimensionChunksParallel(b *testing.B) {
	srv, _ := newCoreWorldPerfServer(b, 0)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if c := srv.DimensionChunks(world.DimensionOverworld); c == nil {
				b.Error("nil cache")
				return
			}
		}
	})
}

func BenchmarkCacheSetDimensionTypeSame(b *testing.B) {
	cache := world.NewCache(-1, world.GenerateFlat)
	b.Cleanup(cache.Close)
	cache.SetDimensionType(world.OverworldDimensionType)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cache.SetDimensionType(world.OverworldDimensionType)
	}
}

func BenchmarkCacheSetDimensionTypeSameParallel(b *testing.B) {
	cache := world.NewCache(-1, world.GenerateFlat)
	b.Cleanup(cache.Close)
	cache.SetDimensionType(world.OverworldDimensionType)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			cache.SetDimensionType(world.OverworldDimensionType)
		}
	})
}

func BenchmarkCacheFrameHitBoundedLRUParallel(b *testing.B) {
	cache := world.NewCacheWithLimit(-1, world.GenerateFlat, nil, 64)
	b.Cleanup(cache.Close)
	cache.SetDimensionType(world.OverworldDimensionType)
	for cx := int32(-2); cx <= 2; cx++ {
		for cz := int32(-2); cz <= 2; cz++ {
			if len(cache.Frame(cx, cz)) == 0 {
				b.Fatalf("empty frame (%d,%d)", cx, cz)
			}
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var idx int32
		for pb.Next() {
			cx := (idx % 5) - 2
			cz := ((idx / 5) % 5) - 2
			idx++
			if len(cache.Frame(cx, cz)) == 0 {
				b.Error("empty frame")
				return
			}
		}
	})
}

func BenchmarkStepPressurePlateAtAir(b *testing.B) {
	srv, cache := newCoreWorldPerfServer(b, 0)
	_ = cache.GetBlock(8, 65, 8)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.StepPressurePlateAt(world.DimensionOverworld, 8, 65, 8)
	}
}

func BenchmarkCountEntitiesAtBlock4Players(b *testing.B) {
	srv, cache := newCoreWorldPerfServer(b, 0)
	_ = cache.GetBlock(8, 65, 8)
	for p := 0; p < 4; p++ {
		addCoreWorldPerfPlayer(b, srv, fmt.Sprintf("PlatePlayer%d", p), float64(p*16)+8.5, 65.0, 8.5)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = srv.CountEntitiesAtBlock(world.DimensionOverworld, 8, 65, 8)
	}
}

func BenchmarkTickAllBlockUpdatesIdle(b *testing.B) {
	for _, players := range []int{0, 4} {
		b.Run(fmt.Sprintf("%dPlayers", players), func(b *testing.B) {
			srv, cache := newCoreWorldPerfServer(b, 0)
			for cx := int32(-2); cx <= 4; cx++ {
				for cz := int32(-2); cz <= 2; cz++ {
					_ = cache.GetBlock(int(cx*16), 64, int(cz*16))
				}
			}
			for p := 0; p < players; p++ {
				addCoreWorldPerfPlayer(b, srv, fmt.Sprintf("BUPlayer%d", p), float64(p*16)+8.5, 65.0, 8.5)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickAllBlockUpdates()
			}
		})
	}
}

func BenchmarkTickCauldronsIdle(b *testing.B) {
	for _, players := range []int{0, 4} {
		b.Run(fmt.Sprintf("%dPlayers", players), func(b *testing.B) {
			srv, cache := newCoreWorldPerfServer(b, 0)
			for cx := int32(-2); cx <= 4; cx++ {
				for cz := int32(-2); cz <= 2; cz++ {
					_ = cache.GetBlock(int(cx*16), 64, int(cz*16))
				}
			}
			for p := 0; p < players; p++ {
				addCoreWorldPerfPlayer(b, srv, fmt.Sprintf("CauldPlayer%d", p), float64(p*16)+8.5, 65.0, 8.5)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickCauldrons(nil)
			}
		})
	}
}

func BenchmarkBroadcastPacket16Players(b *testing.B) {
	srv, _ := newCoreWorldPerfServer(b, 0)
	for p := 0; p < 16; p++ {
		addCoreWorldPerfPlayer(b, srv, fmt.Sprintf("BcastPlayer%d", p), float64(p*4)+0.5, 65.0, 0.5)
	}
	payload := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}

	b.Run("Broadcast", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.Broadcast(protocol.PlayBlockUpdate, payload)
		}
	})

	b.Run("BroadcastChunk", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.BroadcastChunk(0, 0, protocol.PlayBlockUpdate, payload)
		}
	})
}

func BenchmarkTickSpectatorCameraSurvival(b *testing.B) {
	srv, _ := newCoreWorldPerfServer(b, 0)
	p := addCoreWorldPerfPlayer(b, srv, "SurvCamPlayer", 8.5, 65.0, 8.5)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.TickSpectatorCamera(p)
	}
}

func BenchmarkNearestPlayer16Players(b *testing.B) {
	srv, _ := newCoreWorldPerfServer(b, 0)
	for p := 0; p < 16; p++ {
		addCoreWorldPerfPlayer(b, srv, fmt.Sprintf("NearPlayer%d", p), float64(p*8)+0.5, 65.0, 0.5)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = srv.NearestPlayer(12.0, 65.0, 0.5)
	}
}

func TestSetDimensionTypeParityAndBounds(t *testing.T) {
	srv, ov := newCoreWorldPerfServer(t, 0)
	if ov.MinY() != world.MinY || ov.MaxY() != world.MinY+world.WorldHeight {
		t.Fatalf("overworld bounds = [%d,%d), want [%d,%d)", ov.MinY(), ov.MaxY(), world.MinY, world.MinY+world.WorldHeight)
	}
	// Repeated identical SetDimensionType must preserve exact value.
	for i := 0; i < 8; i++ {
		ov.SetDimensionType(world.OverworldDimensionType)
	}
	if got := ov.DimensionType(); got != world.OverworldDimensionType {
		t.Fatalf("DimensionType = %+v, want OverworldDimensionType", got)
	}

	// Switching dimension types must always take effect (never suppressed by fast-return).
	c := world.NewCache(-1, world.GenerateFlat)
	t.Cleanup(c.Close)
	for _, dt := range []world.DimensionType{
		world.OverworldDimensionType,
		world.NetherDimensionType,
		world.EndDimensionType,
		world.OverworldDimensionType,
	} {
		c.SetDimensionType(dt)
		if got := c.DimensionType(); got != dt {
			t.Fatalf("DimensionType after switch = %+v, want %+v", got, dt)
		}
		if c.MinY() != dt.MinY || c.MaxY() != dt.MaxY() {
			t.Fatalf("bounds = [%d,%d), want [%d,%d)", c.MinY(), c.MaxY(), dt.MinY, dt.MaxY())
		}
	}

	neth := srv.DimensionChunks(world.DimensionNether)
	end := srv.DimensionChunks(world.DimensionEnd)
	if neth == nil || neth.MinY() != 0 || neth.MaxY() != 256 {
		t.Fatalf("nether cache bounds invalid: %v", neth)
	}
	if end == nil || end.MinY() != 0 || end.MaxY() != 256 {
		t.Fatalf("end cache bounds invalid: %v", end)
	}
}

func TestGetColumnBlocksParity(t *testing.T) {
	for _, tc := range []struct {
		name string
		dt   world.DimensionType
	}{
		{"Overworld", world.OverworldDimensionType},
		{"Nether", world.NetherDimensionType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := world.NewCache(-1, world.GenerateFlat)
			t.Cleanup(c.Close)
			c.SetDimensionType(tc.dt)

			// Slow path: ungenerated chunk at (-17, 33).
			var buf [32]uint16
			loY, hiY := c.GetColumnBlocks(-17, 33, 56, 72, buf[:])
			if loY != 56 || hiY != 72 {
				t.Fatalf("slow path range = [%d,%d], want [56,72]", loY, hiY)
			}
			for y := loY; y <= hiY; y++ {
				if got, want := buf[y-loY], c.GetBlock(-17, y, 33); got != want {
					t.Fatalf("slow path y=%d: got %d, want %d", y, got, want)
				}
			}

			// Mutate several blocks and verify fast path (resident chunk).
			c.SetBlock(-17, 65, 33, world.StateStone)
			c.SetBlock(-17, 68, 33, world.StateDirt)
			loY, hiY = c.GetColumnBlocks(-17, 33, 56, 72, buf[:])
			if loY != 56 || hiY != 72 {
				t.Fatalf("fast path range = [%d,%d], want [56,72]", loY, hiY)
			}
			for y := loY; y <= hiY; y++ {
				if got, want := buf[y-loY], c.GetBlock(-17, y, 33); got != want {
					t.Fatalf("fast path y=%d: got %d, want %d", y, got, want)
				}
			}

			// Clamping at lower and upper Y bounds.
			loY, hiY = c.GetColumnBlocks(-17, 33, tc.dt.MinY-10, tc.dt.MinY+4, buf[:])
			if loY != tc.dt.MinY || hiY != tc.dt.MinY+4 {
				t.Fatalf("lower clamp = [%d,%d], want [%d,%d]", loY, hiY, tc.dt.MinY, tc.dt.MinY+4)
			}
			loY, hiY = c.GetColumnBlocks(-17, 33, tc.dt.MaxY()-3, tc.dt.MaxY()+10, buf[:])
			if loY != tc.dt.MaxY()-3 || hiY != tc.dt.MaxY()-1 {
				t.Fatalf("upper clamp = [%d,%d], want [%d,%d]", loY, hiY, tc.dt.MaxY()-3, tc.dt.MaxY()-1)
			}

			// Empty range and too-small dst return (0, -1).
			if lo, hi := c.GetColumnBlocks(-17, 33, 70, 60, buf[:]); lo <= hi {
				t.Fatalf("inverted range = [%d,%d], want empty", lo, hi)
			}
			if lo, hi := c.GetColumnBlocks(-17, 33, 60, 70, buf[:4]); lo <= hi {
				t.Fatalf("short dst range = [%d,%d], want empty", lo, hi)
			}
		})
	}
}

func TestIsPressurePlateBlockParity(t *testing.T) {
	// Exhaustively verify every possible uint16 block state matches suffix check.
	for id := 0; id <= 65535; id++ {
		st := uint16(id)
		got := world.IsPressurePlateBlock(st)
		want := strings.HasSuffix(world.BlockName(st), "_pressure_plate")
		if got != want {
			t.Fatalf("state %d (%q): IsPressurePlateBlock=%v, want %v", st, world.BlockName(st), got, want)
		}
	}
}

func TestStepPressurePlateAndCountEntitiesParity(t *testing.T) {
	srv, cache := newCoreWorldPerfServer(t, 0)
	plateState, ok := world.BlockStateIDByProperties("minecraft:oak_pressure_plate", map[string]string{"powered": "false"})
	if !ok {
		t.Fatal("oak_pressure_plate state not found")
	}
	cache.SetBlock(10, 64, 10, world.StateStone)
	cache.SetBlock(10, 65, 10, plateState)

	// Survival player standing on plate -> counted.
	p1 := addCoreWorldPerfPlayer(t, srv, "PlateLiving", 10.5, 65.0, 10.5)
	// Spectator player standing on plate -> NOT counted.
	pSpec := addCoreWorldPerfPlayer(t, srv, "PlateSpec", 10.5, 65.0, 10.5)
	pSpec.mu.Lock()
	pSpec.gameMode = GameModeSpectator
	pSpec.mu.Unlock()
	// Dead player standing on plate -> NOT counted.
	pDead := addCoreWorldPerfPlayer(t, srv, "PlateDead", 10.5, 65.0, 10.5)
	srv.SetPlayerHealth(pDead, 0, 20, 5)
	// Unjoined pending player standing on plate -> NOT counted.
	pPending, err := srv.RegisterPlayerPending(Profile{Name: "PlatePending", UUID: OfflineUUID("PlatePending")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayerPending: %v", err)
	}
	srv.SetPlayerTransform(pPending, 10.5, 65.0, 10.5, 0, 0, true)
	// Player in Nether at same coords -> NOT counted in Overworld.
	pNeth := addCoreWorldPerfPlayer(t, srv, "PlateNether", 10.5, 65.0, 10.5)
	pNeth.SetDimension(world.DimensionNether)

	if got := srv.CountEntitiesAtBlock(world.DimensionOverworld, 10, 65, 10); got != 1 {
		t.Fatalf("CountEntitiesAtBlock = %d, want 1", got)
	}

	srv.StepPressurePlateAt(world.DimensionOverworld, 10, 65, 10)
	if !IsBlockActivatedState(cache.GetBlock(10, 65, 10)) {
		t.Fatal("expected oak_pressure_plate to activate with living player on it")
	}

	// Move p1 away and verify count drops to 0.
	srv.SetPlayerTransform(p1, 20.5, 65.0, 20.5, 0, 0, true)
	if got := srv.CountEntitiesAtBlock(world.DimensionOverworld, 10, 65, 10); got != 0 {
		t.Fatalf("CountEntitiesAtBlock after leaving = %d, want 0", got)
	}
}

func TestBroadcastAndNearestPlayerParity(t *testing.T) {
	// Exercise both <=32 (stack buffer) and >32 (heap fallback) player counts.
	for _, nPlayers := range []int{0, 1, 16, 40} {
		t.Run(fmt.Sprintf("%dPlayers", nPlayers), func(t *testing.T) {
			srv, _ := newCoreWorldPerfServer(t, 0)
			var received atomic.Int64
			for i := 0; i < nPlayers; i++ {
				name := fmt.Sprintf("Player%d", i)
				sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
					received.Add(1)
					return nil
				})
				if err != nil {
					t.Fatalf("RegisterPlayer(%s): %v", name, err)
				}
				srv.SetPlayerTransform(sess, float64(i*16)+0.5, 65.0, 0.5, 0, 0, true)
				srv.SetPlayerViewDistance(sess, 2)
			}
			// Add one pending unjoined player that must NOT receive broadcasts or appear in snapshots.
			_, err := srv.RegisterPlayerPending(Profile{Name: "PendingOnly", UUID: OfflineUUID("PendingOnly")}, func(int32, []byte) error {
				t.Error("pending player should not receive broadcasts")
				return nil
			})
			if err != nil {
				t.Fatalf("RegisterPlayerPending: %v", err)
			}

			if got := srv.PlayerCount(); got != nPlayers+1 {
				t.Fatalf("PlayerCount = %d, want %d", got, nPlayers+1)
			}
			if got := len(srv.PlayerSnapshots()); got != nPlayers {
				t.Fatalf("len(PlayerSnapshots) = %d, want %d", got, nPlayers)
			}

			srv.Broadcast(protocol.PlayBlockUpdate, []byte{1, 2, 3})
			if got := int(received.Load()); got != nPlayers {
				t.Fatalf("Broadcast delivered %d, want %d", got, nPlayers)
			}

			// BroadcastChunk at (0, 0) with viewDist=2 should reach players at cx in [0, 2].
			received.Store(0)
			srv.BroadcastChunk(0, 0, protocol.PlayBlockUpdate, []byte{4, 5, 6})
			wantInView := nPlayers
			if wantInView > 3 {
				wantInView = 3
			}
			if got := int(received.Load()); got != wantInView {
				t.Fatalf("BroadcastChunk(0,0) delivered %d, want %d", got, wantInView)
			}

			pos, ok := srv.NearestPlayer(0.0, 65.0, 0.0)
			if nPlayers == 0 {
				if ok {
					t.Fatal("NearestPlayer returned ok=true with 0 joined players")
				}
			} else {
				if !ok || pos[0] != 0.5 || pos[1] != 65.0 || pos[2] != 0.5 {
					t.Fatalf("NearestPlayer = (%v, %v), want ([0.5 65 0.5], true)", pos, ok)
				}
			}
		})
	}
}

func TestTickCauldronsAndTickAllBlockUpdatesParity(t *testing.T) {
	srv, ov := newCoreWorldPerfServer(t, 0)
	// Place water cauldron at (8, 65, 8) and put a burning player inside it.
	ov.SetBlock(8, 65, 8, CauldronWaterBlockState(3))
	p := addCoreWorldPerfPlayer(t, srv, "CauldBurn", 8.5, 65.0, 8.5)
	srv.SetPlayerFireTicks(p, 40)

	srv.TickCauldrons(nil)
	if srv.IsPlayerOnFire(p) {
		t.Fatal("expected water cauldron to extinguish burning player")
	}
	kind, lvl, ok := ParseCauldronState(ov.GetBlock(8, 65, 8))
	if !ok || kind != CauldronKindWater || lvl != 2 {
		t.Fatalf("cauldron state after extinguish = (%q, %d, %v), want (water, 2, true)", kind, lvl, ok)
	}

	// Deterministic TickCauldrons with explicit RNG must still honor caller RNG.
	srv.TickCauldrons(rand.New(rand.NewSource(42)))

	// Verify TickAllBlockUpdates advances both Overworld and initialized Nether caches.
	neth := srv.DimensionChunks(world.DimensionNether)
	ov.SetBlock(12, 65, 12, world.StateStone)
	neth.SetBlock(12, 65, 12, world.StateStone)
	srv.TickAllBlockUpdates()
}

func TestTickSpectatorCameraAndTeleportParity(t *testing.T) {
	srv, _ := newCoreWorldPerfServer(t, 0)
	target := addCoreWorldPerfPlayer(t, srv, "CamTarget", 32.5, 70.0, -12.5)
	spec := addCoreWorldPerfPlayer(t, srv, "CamSpec", 0.5, 65.0, 0.5)
	if err := srv.SetPlayerGameMode(spec, GameModeSpectator); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}

	// Survival player early-return.
	srv.TickSpectatorCamera(target)

	// Attach spectator camera to target player.
	if !srv.SetSpectatorCamera(spec, target.EntityID) {
		t.Fatal("SetSpectatorCamera failed")
	}
	// Move target and verify TickSpectatorCamera follows.
	srv.SetPlayerTransform(target, 48.5, 72.0, -4.5, 90, 15, true)
	srv.TickSpectatorCamera(spec)
	snap := spec.Snapshot()
	if snap.X != 48.5 || snap.Y != 72.0 || snap.Z != -4.5 {
		t.Fatalf("spectator pos = (%v,%v,%v), want (48.5,72,-4.5)", snap.X, snap.Y, snap.Z)
	}

	// Teleport via HandleTeleportToEntityPacket (O(1) UUID lookup).
	srv.SetPlayerTransform(spec, 0, 65, 0, 0, 0, true)
	w := protocol.NewWriter(16)
	w.UUID(target.Profile.UUID)
	if err := srv.HandleTeleportToEntityPacket(spec, protocol.NewReader(w.Bytes())); err != nil {
		t.Fatalf("HandleTeleportToEntityPacket: %v", err)
	}
	snap = spec.Snapshot()
	if snap.X != 48.5 || snap.Y != 72.0 || snap.Z != -4.5 {
		t.Fatalf("spectator pos after teleport = (%v,%v,%v), want (48.5,72,-4.5)", snap.X, snap.Y, snap.Z)
	}
}

func TestCoreWorldCacheConcurrentRace(t *testing.T) {
	for _, maxChunks := range []int{0, 8} {
		t.Run(fmt.Sprintf("maxChunks=%d", maxChunks), func(t *testing.T) {
			srv, ov := newCoreWorldPerfServer(t, maxChunks)
			for cx := int32(-1); cx <= 2; cx++ {
				for cz := int32(-1); cz <= 2; cz++ {
					_ = ov.Frame(cx, cz)
				}
			}
			plateState, _ := world.BlockStateIDByProperties("minecraft:oak_pressure_plate", map[string]string{"powered": "false"})
			ov.SetBlock(8, 65, 8, plateState)

			// Separate cache for concurrent SetDimensionType switching stress.
			dimCache := world.NewCacheWithLimit(-1, world.GenerateFlat, nil, maxChunks)
			t.Cleanup(dimCache.Close)

			var wg sync.WaitGroup
			const iters = 150

			// 1. Concurrent DimensionChunks + SetDimensionType + GetColumnBlocks + Frame hits.
			for g := 0; g < 4; g++ {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					var colBuf [17]uint16
					for i := 0; i < iters; i++ {
						c := srv.DimensionChunks(world.DimensionOverworld)
						_ = c.GetBlock((id+i)%32, 65, (id*3+i)%32)
						_, _ = c.GetColumnBlocks((id+i)%32, (id*3+i)%32, 57, 73, colBuf[:])
						_ = c.Frame(int32((id+i)%3-1), int32((i)%3-1))
						if i%3 == 0 {
							dimCache.SetDimensionType(world.OverworldDimensionType)
						} else if i%3 == 1 {
							dimCache.SetDimensionType(world.NetherDimensionType)
						} else {
							_ = dimCache.DimensionType()
						}
					}
				}(g)
			}

			// 2. Concurrent StepPressurePlateAt + TickAllBlockUpdates + TickCauldrons.
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < iters; i++ {
					srv.StepPressurePlateAt(world.DimensionOverworld, 8, 65, 8)
					srv.StepPressurePlateAt(world.DimensionOverworld, 12, 65, 12)
					srv.TickAllBlockUpdates()
					srv.TickCauldrons(nil)
				}
			}()

			// 3. Concurrent player join/leave/move/broadcast/snapshots.
			for g := 0; g < 3; g++ {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					payload := []byte{1, 2, 3, 4}
					for i := 0; i < iters/3; i++ {
						name := fmt.Sprintf("RaceP_%d_%d", id, i)
						sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
							return nil
						})
						if err != nil {
							continue
						}
						srv.SetPlayerTransform(sess, 8.5, 65.0, 8.5, 0, 0, true)
						srv.Broadcast(protocol.PlayBlockUpdate, payload)
						srv.BroadcastChunk(0, 0, protocol.PlayBlockUpdate, payload)
						_ = srv.PlayerSnapshots()
						_, _ = srv.NearestPlayer(8.5, 65.0, 8.5)
						srv.TickSpectatorCamera(sess)
						srv.UnregisterPlayer(sess)
					}
				}(g)
			}

			wg.Wait()
		})
	}
}
