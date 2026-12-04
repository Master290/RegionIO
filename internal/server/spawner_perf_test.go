package server

import (
	"fmt"
	"math"
	"math/rand"
	"sync"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

func perfMakeFlatBiomeGen(biomeName string, surfaceY int, surfaceState uint16) world.Generator {
	idx := registry.Index("minecraft:worldgen/biome", biomeName)
	biomeID := uint16(0)
	if idx >= 0 {
		biomeID = uint16(idx)
	}
	return func(cx, cz int32) *world.Chunk {
		c := world.NewChunk(cx, cz, biomeID)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				c.SetBlock(lx, surfaceY-1, lz, world.StateStone)
				c.SetBlock(lx, surfaceY, lz, surfaceState)
			}
		}
		return c
	}
}

func perfSetupTickServer(tb testing.TB, numMobs, numPlayers int) (*Server, []int32) {
	tb.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxPlayers = numPlayers + 4
	cfg.MaxViewDistance = 4
	cfg.WorldSeed = 424242

	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	srv.SetDifficulty(DifficultyNormal)
	srv.SetWorldTime(1000, 6000)

	noopSend := func(int32, []byte) error { return nil }
	for i := 0; i < numPlayers; i++ {
		name := fmt.Sprintf("PerfPlayer%02d", i)
		sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, noopSend)
		if err != nil {
			tb.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		// Spread players across a realistic area with overlapping tracking ranges.
		px := float64((i%4)*32) + 8.5
		pz := float64((i/4)*32) + 8.5
		srv.SetPlayerTransform(sess, px, float64(world.FlatSurfaceY+1), pz, 0, 0, true)
		srv.SetPlayerViewDistance(sess, 4)
		// Creative mode avoids players dying mid-benchmark while still being valid targets/viewers.
		_ = srv.SetPlayerGameMode(sess, GameModeCreative)
	}

	mobTypes := []struct {
		name string
		id   int
	}{
		{MobTypeZombie, 100},
		{MobTypeSkeleton, 101},
		{MobTypeCreeper, 102},
		{MobTypeSpider, 103},
		{MobTypePig, 77},
		{MobTypeCow, 78},
		{MobTypeSheep, 79},
		{MobTypeChicken, 80},
	}

	ids := make([]int32, numMobs)
	surfaceFeetY := float64(world.FlatSurfaceY + 1)
	for i := 0; i < numMobs; i++ {
		mt := mobTypes[i%len(mobTypes)]
		mx := float64((i%25)*6) + 4.5
		mz := float64((i/25)*6) + 4.5
		ids[i] = srv.Entities().Add(&world.Entity{
			TypeID:   mt.id,
			TypeName: mt.name,
			X:        mx,
			Y:        surfaceFeetY,
			Z:        mz,
			OnGround: true,
		})
	}

	return srv, ids
}

func perfSetupNaturalSpawnServer(tb testing.TB, numPlayers, numMobs int, multiDim bool) *Server {
	tb.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxPlayers = numPlayers + 4
	cfg.MaxViewDistance = 6
	cfg.WorldSeed = 98765

	plainsGen := perfMakeFlatBiomeGen("minecraft:plains", 63, world.StateGrass)
	srv, err := NewWithCache(cfg, world.NewCache(-1, plainsGen))
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	srv.SetDifficulty(DifficultyNormal)
	srv.SetWorldTime(5000, 18000) // Nighttime so hostile spawning is active too.

	if multiDim {
		netherCache := world.NewCache(-1, perfMakeFlatBiomeGen("minecraft:nether_wastes", 63, world.StateNetherrack))
		netherCache.SetDimensionType(world.NetherDimensionType)
		endCache := world.NewCache(-1, perfMakeFlatBiomeGen("minecraft:the_end", 63, world.StateStone))
		endCache.SetDimensionType(world.EndDimensionType)
		ds := srv.dimState()
		ds.mu.Lock()
		ds.caches[world.DimensionNether] = netherCache
		ds.caches[world.DimensionEnd] = endCache
		ds.mu.Unlock()
	}

	noopSend := func(int32, []byte) error { return nil }
	dims := []string{world.DimensionOverworld}
	if multiDim {
		dims = []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd}
	}

	for i := 0; i < numPlayers; i++ {
		name := fmt.Sprintf("SpawnPlayer%02d", i)
		sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, noopSend)
		if err != nil {
			tb.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		dim := dims[i%len(dims)]
		sess.SetDimension(dim)
		px := float64((i%4)*48) + 8.5
		pz := float64((i/4)*48) + 8.5
		srv.SetPlayerTransform(sess, px, 64.0, pz, 0, 0, true)
		srv.SetPlayerViewDistance(sess, 6)
	}

	overworldMobs := []string{MobTypeZombie, MobTypeSkeleton, MobTypeCreeper, MobTypeSpider, MobTypeCow, MobTypeSheep, MobTypePig, MobTypeEnderman}
	netherMobs := []string{MobTypeZombifiedPiglin, MobTypePiglin, MobTypeGhast, MobTypeMagmaCube, MobTypeEnderman}
	for i := 0; i < numMobs; i++ {
		dim := dims[i%len(dims)]
		var typeName string
		switch dim {
		case world.DimensionNether:
			typeName = netherMobs[i%len(netherMobs)]
		case world.DimensionEnd:
			typeName = MobTypeEnderman
		default:
			typeName = overworldMobs[i%len(overworldMobs)]
		}
		mx := float64((i%20)*8) + 12.5
		mz := float64((i/20)*8) + 12.5
		srv.Entities().Add(&world.Entity{
			TypeID:    77 + (i % 10),
			TypeName:  typeName,
			Dimension: dim,
			X:         mx,
			Y:         64.0,
			Z:         mz,
			OnGround:  true,
		})
	}

	return srv
}

func BenchmarkEntityTrackerTickAndBroadcast(b *testing.B) {
	cases := []struct {
		name    string
		mobs    int
		players int
	}{
		{"100mobs_4players", 100, 4},
		{"500mobs_4players", 500, 4},
		{"500mobs_16players", 500, 16},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv, _ := perfSetupTickServer(b, tc.mobs, tc.players)
			defer srv.Close()
			tracker := NewEntityTracker()
			rng := rand.New(rand.NewSource(1234))

			// Warm up chunks, mobStates, and initial viewer spawn packets.
			for w := 0; w < 5; w++ {
				tracker.TickAndBroadcast(srv, rng)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tracker.TickAndBroadcast(srv, rng)
			}
		})
	}
}

func BenchmarkTickEntities(b *testing.B) {
	cases := []struct {
		name    string
		mobs    int
		players int
	}{
		{"100mobs_4players", 100, 4},
		{"500mobs_16players", 500, 16},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv, _ := perfSetupTickServer(b, tc.mobs, tc.players)
			defer srv.Close()
			rng := rand.New(rand.NewSource(5678))

			for w := 0; w < 5; w++ {
				srv.TickEntities(rng)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickEntities(rng)
			}
		})
	}
}

func BenchmarkEntityTrackerSyncScaled(b *testing.B) {
	cases := []struct {
		name      string
		mobs      int
		players   int
		moveCount int
	}{
		{"100mobs_4players_25moving", 100, 4, 25},
		{"500mobs_16players_125moving", 500, 16, 125},
		{"500mobs_16players_stationary", 500, 16, 0},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv, ids := perfSetupTickServer(b, tc.mobs, tc.players)
			defer srv.Close()
			tracker := NewEntityTracker()
			tracker.Sync(srv)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if tc.moveCount > 0 {
					step := float64(i&1)*0.125 - 0.0625
					yaw := float32((i * 7) & 0xff)
					for _, id := range ids[:tc.moveCount] {
						srv.Entities().Update(id, func(e *world.Entity) {
							e.X += step
							e.Yaw = yaw
						})
					}
				}
				tracker.Sync(srv)
			}
		})
	}
}

func BenchmarkTickNaturalMobSpawning(b *testing.B) {
	cases := []struct {
		name     string
		players  int
		mobs     int
		multiDim bool
	}{
		{"Overworld_4players_100mobs", 4, 100, false},
		{"Overworld_16players_300mobs", 16, 300, false},
		{"MultiDim_8players_200mobs", 8, 200, true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv := perfSetupNaturalSpawnServer(b, tc.players, tc.mobs, tc.multiDim)
			defer srv.Close()
			rng := rand.New(rand.NewSource(9999))

			// Warm up chunk generation around players so benchmark measures steady-state spawning.
			for w := 0; w < 3; w++ {
				srv.TickNaturalMobSpawning(rng)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickNaturalMobSpawning(rng)
			}
		})
	}
}

func TestSpawnerPerfLightAtMatchesLightUpdateDecode(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	feetY := world.FlatSurfaceY + 1
	// Add a glowstone block and an enclosed dark stone chamber to test both sky & block light.
	srv.Chunks().SetBlock(8, feetY, 8, world.StateGlowstone)
	for dx := -2; dx <= 2; dx++ {
		for dz := -2; dz <= 2; dz++ {
			srv.Chunks().SetBlock(-20+dx, feetY+3, -20+dz, world.StateStone)
			if dx == -2 || dx == 2 || dz == -2 || dz == 2 {
				srv.Chunks().SetBlock(-20+dx, feetY, -20+dz, world.StateStone)
				srv.Chunks().SetBlock(-20+dx, feetY+1, -20+dz, world.StateStone)
				srv.Chunks().SetBlock(-20+dx, feetY+2, -20+dz, world.StateStone)
			}
		}
	}

	probes := [][3]int{
		{8, feetY, 8},
		{9, feetY, 8},
		{12, feetY, 8},
		{0, feetY + 10, 0},
		{-20, feetY, -20},
		{-20, feetY + 1, -20},
		{-20, feetY + 4, -20},
		{0, world.MinY - 1, 0},
		{0, world.MinY + world.WorldHeight, 0},
	}
	for _, p := range probes {
		gotSky, gotBlk := srv.LightAt(p[0], p[1], p[2])
		if p[1] < world.MinY || p[1] >= world.MinY+world.WorldHeight {
			if gotSky != 0 || gotBlk != 0 {
				t.Fatalf("out-of-bounds LightAt(%v) = (%d,%d), want (0,0)", p, gotSky, gotBlk)
			}
			continue
		}
		raw, err := srv.Chunks().LightUpdate(int32(p[0]>>4), int32(p[2]>>4))
		if err != nil {
			t.Fatalf("LightUpdate(%v): %v", p, err)
		}
		wantSky, wantBlk, ok := decodeLightFromUpdate(raw, p[0], p[1], p[2])
		if !ok {
			t.Fatalf("decodeLightFromUpdate(%v) failed", p)
		}
		if gotSky != wantSky || gotBlk != wantBlk {
			t.Fatalf("LightAt(%v) = (%d,%d), want (%d,%d)", p, gotSky, gotBlk, wantSky, wantBlk)
		}
	}
}

func bruteForceSpawnableChunks(players []PlayerSnapshot) int {
	if len(players) <= 1 {
		return NaturalSpawnerMagicNumber
	}
	seen := make(map[[2]int32]struct{}, len(players)*NaturalSpawnerMagicNumber)
	for i := range players {
		pcx := int32(int64(math.Floor(players[i].X)) >> 4)
		pcz := int32(int64(math.Floor(players[i].Z)) >> 4)
		for dx := int32(-naturalSpawnLocalCapChunks); dx <= naturalSpawnLocalCapChunks; dx++ {
			for dz := int32(-naturalSpawnLocalCapChunks); dz <= naturalSpawnLocalCapChunks; dz++ {
				seen[[2]int32{pcx + dx, pcz + dz}] = struct{}{}
			}
		}
	}
	if len(seen) < NaturalSpawnerMagicNumber {
		return NaturalSpawnerMagicNumber
	}
	return len(seen)
}

func TestSpawnerPerfCountSpawnableChunksSweepLineParity(t *testing.T) {
	rng := rand.New(rand.NewSource(20261204))
	// Cover 0, 1, 2, duplicate, negative, large (>32 stack threshold), and 50 random layouts.
	cases := [][]PlayerSnapshot{
		nil,
		{{X: 0, Z: 0}},
		{{X: 8, Z: 8}, {X: 12, Z: 14}},         // identical chunk
		{{X: -1, Z: -1}, {X: -256, Z: 512}},    // negative + disjoint
		{{X: 0, Z: 0}, {X: 16 * 8, Z: 16 * 8}}, // partial overlap
		{{X: 0, Z: 0}, {X: 16 * 17, Z: 0}, {X: 16 * 8, Z: 0}}, // touching + bridge
	}
	for _, n := range []int{2, 4, 8, 16, 40} {
		for trial := 0; trial < 10; trial++ {
			ps := make([]PlayerSnapshot, n)
			spread := 320.0
			if trial%2 == 1 {
				spread = 2000.0
			}
			for i := range ps {
				ps[i] = PlayerSnapshot{
					X: (rng.Float64()*2 - 1) * spread,
					Z: (rng.Float64()*2 - 1) * spread,
				}
			}
			cases = append(cases, ps)
		}
	}

	for idx, ps := range cases {
		want := bruteForceSpawnableChunks(ps)
		got := countSpawnableChunksForPlayers(ps)
		if got != want {
			t.Fatalf("case %d (n=%d): countSpawnableChunksForPlayers = %d, want %d", idx, len(ps), got, want)
		}
		sp := make([]spawnPlayer, len(ps))
		for i := range ps {
			sp[i] = spawnPlayer{
				cx: int32(int64(math.Floor(ps[i].X)) >> 4),
				cz: int32(int64(math.Floor(ps[i].Z)) >> 4),
			}
		}
		if gotSP := countSpawnableChunksForSpawnPlayers(sp); gotSP != want {
			t.Fatalf("case %d (n=%d): countSpawnableChunksForSpawnPlayers = %d, want %d", idx, len(ps), gotSP, want)
		}
	}
}

func TestSpawnerPerfMobCategoryFastAndSpawnCostParity(t *testing.T) {
	samples := []string{
		MobTypeZombie, MobTypeZombieVillager, MobTypeHusk, MobTypeDrowned,
		MobTypeSkeleton, MobTypeStray, MobTypeBogged, MobTypeParched, MobTypeWitherSkeleton,
		MobTypeCreeper, MobTypeSpider, MobTypeCaveSpider, MobTypeEnderman, MobTypeEndermite,
		MobTypeSilverfish, MobTypeSlime, MobTypeMagmaCube, MobTypeBlaze, MobTypeGhast,
		MobTypePhantom, MobTypeBreeze, MobTypeWitch, MobTypeVindicator, MobTypePillager,
		MobTypeEvoker, MobTypeRavager, MobTypeVex, MobTypeIllusioner,
		MobTypeGuardian, MobTypeElderGuardian, MobTypeShulker,
		MobTypePiglin, MobTypePiglinBrute, MobTypeZombifiedPiglin, MobTypeHoglin, MobTypeZoglin,
		MobTypeWarden, MobTypeWither, MobTypeEnderDragon, MobTypeCreaking, MobTypeZombieNautilus, MobTypeCamelHusk,
		MobTypePig, MobTypeCow, MobTypeMooshroom, MobTypeSheep, MobTypeChicken,
		MobTypeRabbit, MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse,
		MobTypeLlama, MobTypeTraderLlama, MobTypeCamel, MobTypeSniffer, MobTypeArmadillo,
		MobTypeWolf, MobTypeCat, MobTypeOcelot, MobTypeParrot, MobTypeFox, MobTypePanda,
		MobTypeBee, MobTypeGoat, MobTypeFrog, MobTypeTadpole, MobTypeTurtle, MobTypeStrider,
		MobTypeAllay, MobTypeHappyGhast, "minecraft:polar_bear",
		MobTypeBat, MobTypeAxolotl, MobTypeGlowSquid, MobTypeSquid, MobTypeDolphin, MobTypeNautilus,
		MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish,
		MobTypeVillager, MobTypeIronGolem, MobTypeSnowGolem,
		EntityTypeFishingBobber, EntityTypeLlamaSpit, EntityTypeLightning, EntityTypeEvokerFangs,
		EntityTypeShulkerBullet, EntityTypeFireball, EntityTypeArmorStand,
		"minecraft:item", "minecraft:experience_orb", "minecraft:arrow", "minecraft:snowball",
		"minecraft:boat", "minecraft:minecart", "minecraft:painting", "minecraft:item_frame",
		// Non-canonical variants:
		"zombie", "MINECRAFT:SKELETON", "  minecraft:enderman  ", "Strider", "ghast", "",
	}
	for _, s := range samples {
		norm := canonicalNameFast(s)
		if wantNorm := canonicalResourceName(s); norm != wantNorm {
			t.Fatalf("canonicalNameFast(%q) = %q, want %q", s, norm, wantNorm)
		}
		if got, want := mobCategoryFast(norm), MobCategoryForEntityType(s); got != want {
			t.Fatalf("mobCategoryFast(%q) = %v, want %v", s, got, want)
		}
		if got, want := hasBiomeSpawnCostCandidateFast(norm), hasBiomeSpawnCostCandidate2612(s); got != want {
			t.Fatalf("hasBiomeSpawnCostCandidateFast(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestEntityTrackerDenseAndOverflowParity(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxPlayers = 8
	cfg.MaxViewDistance = 4
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Exercise both multi-viewer shared-snapshot path AND dense/overflow ID transitions.
	var recA, recB packetRecorder
	sessA, err := srv.RegisterPlayer(Profile{Name: "Alice", UUID: OfflineUUID("Alice")}, recA.send)
	if err != nil {
		t.Fatal(err)
	}
	sessB, err := srv.RegisterPlayer(Profile{Name: "Bob", UUID: OfflineUUID("Bob")}, recB.send)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetPlayerTransform(sessA, 8, 80, 8, 0, 0, true)
	srv.SetPlayerViewDistance(sessA, 4)
	srv.SetPlayerTransform(sessB, 24, 80, 8, 0, 0, true)
	srv.SetPlayerViewDistance(sessB, 4)

	id1 := srv.Entities().Add(&world.Entity{TypeID: 77, TypeName: MobTypePig, X: 10, Y: 65, Z: 10, OnGround: true})
	id2 := srv.Entities().Add(&world.Entity{TypeID: 78, TypeName: MobTypeCow, X: 20, Y: 65, Z: 10, OnGround: true})

	tracker := NewEntityTracker()
	tracker.Sync(srv)
	if got := len(recA.take()); got != 2 {
		t.Fatalf("Alice initial spawn count = %d, want 2", got)
	}
	if got := len(recB.take()); got != 2 {
		t.Fatalf("Bob initial spawn count = %d, want 2", got)
	}

	// Stationary tick sends 0 packets to both viewers.
	tracker.Sync(srv)
	if len(recA.take()) != 0 || len(recB.take()) != 0 {
		t.Fatal("expected 0 packets on stationary tick")
	}

	// Small move + rotation on id1 -> PlayMoveEntityPosRot for both viewers.
	srv.Entities().Update(id1, func(e *world.Entity) {
		e.X = 10.5
		e.Yaw = 90
	})
	tracker.Sync(srv)
	pktsA := recA.take()
	pktsB := recB.take()
	if len(pktsA) != 1 || pktsA[0].id != protocol.PlayMoveEntityPosRot {
		t.Fatalf("Alice delta move = %v, want 1 PlayMoveEntityPosRot", pktsA)
	}
	if len(pktsB) != 1 || pktsB[0].id != protocol.PlayMoveEntityPosRot {
		t.Fatalf("Bob delta move = %v, want 1 PlayMoveEntityPosRot", pktsB)
	}

	// Large teleport on id2 (>8 blocks) -> PlayTeleportEntity for both viewers.
	srv.Entities().Update(id2, func(e *world.Entity) {
		e.X = 34.0
	})
	tracker.Sync(srv)
	pktsA = recA.take()
	pktsB = recB.take()
	if len(pktsA) != 1 || pktsA[0].id != protocol.PlayTeleportEntity {
		t.Fatalf("Alice teleport = %v, want 1 PlayTeleportEntity", pktsA)
	}
	if len(pktsB) != 1 || pktsB[0].id != protocol.PlayTeleportEntity {
		t.Fatalf("Bob teleport = %v, want 1 PlayTeleportEntity", pktsB)
	}

	// Remove both -> batched PlayRemoveEntities; verify viewerEntityState handles overflow IDs directly too.
	srv.Entities().Remove(id1)
	srv.Entities().Remove(id2)
	tracker.Sync(srv)
	if pkts := recA.take(); len(pkts) != 1 || pkts[0].id != protocol.PlayRemoveEntities {
		t.Fatalf("Alice despawn = %v, want 1 PlayRemoveEntities", pkts)
	}
	if pkts := recB.take(); len(pkts) != 1 || pkts[0].id != protocol.PlayRemoveEntities {
		t.Fatalf("Bob despawn = %v, want 1 PlayRemoveEntities", pkts)
	}

	// Direct unit test of viewerEntityState dense + overflow + negative IDs + re-anchor.
	st := &viewerEntityState{}
	testIDs := []int32{1001, 1002, 4095, 4096, 100000, -50, math.MaxInt32}
	for i, id := range testIDs {
		st.setIndex(id, i)
		st.tracked = append(st.tracked, trackedEntity{id: id})
	}
	for i, id := range testIDs {
		got, ok := st.lookup(id)
		if !ok || got != i {
			t.Fatalf("lookup(%d) = (%d, %v), want (%d, true)", id, got, ok, i)
		}
	}
	for _, id := range testIDs {
		st.deleteIndex(id)
		if _, ok := st.lookup(id); ok {
			t.Fatalf("lookup(%d) still found after deleteIndex", id)
		}
	}
}

func TestSpawnerPerfFelineAndArmadilloAvoidance(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.SetWorldTime(1000, 18000) // Night so spider is naturally hostile unless fleeing armadillo.

	feetY := float64(world.FlatSurfaceY + 1)
	creeperID := srv.Entities().Add(&world.Entity{TypeID: 102, TypeName: MobTypeCreeper, X: 10.5, Y: feetY, Z: 10.5, OnGround: true})
	srv.Entities().Add(&world.Entity{TypeID: 90, TypeName: MobTypeCat, X: 12.5, Y: feetY, Z: 10.5, OnGround: true})

	spiderID := srv.Entities().Add(&world.Entity{TypeID: 103, TypeName: MobTypeSpider, X: 40.5, Y: feetY, Z: 10.5, OnGround: true})
	srv.Entities().Add(&world.Entity{TypeID: 91, TypeName: MobTypeArmadillo, X: 42.5, Y: feetY, Z: 10.5, OnGround: true})

	rng := rand.New(rand.NewSource(777))
	for i := 0; i < 5; i++ {
		srv.TickEntities(rng)
	}

	creeper := srv.Entities().Get(creeperID)
	if creeper == nil || creeper.X >= 10.5 {
		t.Fatalf("expected creeper to flee cat (X < 10.5), got %+v", creeper)
	}
	spider := srv.Entities().Get(spiderID)
	if spider == nil || spider.X >= 40.5 {
		t.Fatalf("expected spider to flee unrolled armadillo (X < 40.5), got %+v", spider)
	}
}

func TestEntityTrackerTickAndSpawnConcurrentRace(t *testing.T) {
	srv := perfSetupNaturalSpawnServer(t, 4, 60, true)
	defer srv.Close()

	var wg sync.WaitGroup
	wg.Add(4)

	// Goroutine 1: 20-TPS entity tick + broadcast loop.
	go func() {
		defer wg.Done()
		rng := rand.New(rand.NewSource(11))
		for i := 0; i < 20; i++ {
			srv.TickEntities(rng)
		}
	}()

	// Goroutine 2: concurrent natural mob spawning loop.
	go func() {
		defer wg.Done()
		rng := rand.New(rand.NewSource(22))
		for i := 0; i < 20; i++ {
			srv.TickNaturalMobSpawning(rng)
		}
	}()

	// Goroutine 3: concurrent BroadcastEntities syncs.
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			srv.BroadcastEntities()
		}
	}()

	// Goroutine 4: concurrent player join/move/leave & entity add/remove churn.
	go func() {
		defer wg.Done()
		noopSend := func(int32, []byte) error { return nil }
		for i := 0; i < 10; i++ {
			name := fmt.Sprintf("RaceChurn%d", i)
			sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, noopSend)
			if err == nil {
				srv.SetPlayerTransform(sess, float64(i*8)+4.5, 64.0, 4.5, float32(i*15), 0, true)
				srv.SetPlayerViewDistance(sess, 4)
			}
			id := srv.Entities().Add(&world.Entity{
				TypeID:   77,
				TypeName: MobTypePig,
				X:        float64(i*4) + 2.5,
				Y:        64.0,
				Z:        2.5,
				OnGround: true,
			})
			srv.Entities().Update(id, func(e *world.Entity) {
				e.X += 1.0
			})
			if i%2 == 0 {
				srv.Entities().Remove(id)
			}
			if sess != nil {
				srv.UnregisterPlayer(sess)
			}
		}
	}()

	wg.Wait()
}
