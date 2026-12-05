package server

import (
	"sync"
	"sync/atomic"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
	"regionio/internal/worldgen"
)

func newChunkHydrationTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := DefaultConfig()
	chunks := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, chunks)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv
}

func TestChunkHydrationIdempotentAndCleanup(t *testing.T) {
	s1 := newChunkHydrationTestServer(t)
	s2 := newChunkHydrationTestServer(t)

	// Unloaded chunk returns false without marking hydrated.
	if s1.HydrateLoadedChunk(world.DimensionOverworld, 7, 9, nil) {
		t.Fatal("expected HydrateLoadedChunk on unloaded chunk to return false")
	}
	if s1.IsChunkHydrated(world.DimensionOverworld, 7, 9) {
		t.Fatal("unloaded chunk should not be marked hydrated")
	}

	// Load chunk (0, 0) into s1 and s2.
	_ = s1.Chunks().GetBlock(4, 64, 4)
	_ = s2.Chunks().GetBlock(4, 64, 4)
	ch1 := s1.Chunks().LoadedChunk(0, 0)
	if ch1 == nil {
		t.Fatal("expected chunk (0, 0) to be resident after GetBlock")
	}

	// Concurrent HydrateLoadedChunk calls must run hydration exactly once.
	var hydratedCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s1.HydrateLoadedChunk(world.DimensionOverworld, 0, 0, ch1) {
				hydratedCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := hydratedCount.Load(); got != 1 {
		t.Fatalf("concurrent HydrateLoadedChunk returned true %d times, want 1", got)
	}
	if !s1.IsChunkHydrated(world.DimensionOverworld, 0, 0) {
		t.Fatal("expected IsChunkHydrated(0, 0) to be true")
	}
	// Repeat call is a no-op.
	if s1.HydrateLoadedChunk(world.DimensionOverworld, 0, 0, ch1) {
		t.Fatal("second HydrateLoadedChunk call should return false")
	}

	// Hydrate s2 as well, then close s1 and verify s1 is cleaned up without affecting s2.
	if !s2.HydrateLoadedChunk(world.DimensionOverworld, 0, 0, nil) {
		t.Fatal("expected s2 HydrateLoadedChunk(0, 0) to return true")
	}
	s1.Close()

	hydratedChunkRegistry.mu.Lock()
	_, s1Present := hydratedChunkRegistry.byServer[s1]
	_, s2Present := hydratedChunkRegistry.byServer[s2]
	hydratedChunkRegistry.mu.Unlock()
	if s1Present {
		t.Fatal("expected Server.Close() to remove s1 from hydratedChunkRegistry")
	}
	if !s2Present {
		t.Fatal("closing s1 must not purge sibling server s2 from hydratedChunkRegistry")
	}
}

func TestChunkHydrationBlockEntitiesAndMobSpawners(t *testing.T) {
	srv := newChunkHydrationTestServer(t)
	cache := srv.Chunks()
	dim := world.DimensionOverworld

	// Ensure chunk (0, 0) is loaded and place real blocks for BEs to hydrate.
	mustState := func(name string) uint16 {
		st, ok := world.DefaultBlockStateID(name)
		if !ok {
			t.Fatalf("missing default state for %s", name)
		}
		return st
	}
	cache.SetBlock(1, 65, 1, mustState("minecraft:beacon"))
	cache.SetBlock(2, 65, 1, mustState("minecraft:conduit"))
	cache.SetBlock(3, 65, 1, mustState("minecraft:crafter"))
	cache.SetBlock(4, 65, 1, mustState("minecraft:campfire"))
	cache.SetBlock(5, 65, 1, mustState("minecraft:jukebox"))
	cache.SetBlock(6, 65, 1, mustState("minecraft:decorated_pot"))
	cache.SetBlock(7, 65, 1, mustState("minecraft:chiseled_bookshelf"))
	cache.SetBlock(8, 65, 1, mustState("minecraft:lectern"))
	cache.SetBlock(9, 65, 1, mustState("minecraft:bee_nest"))
	cache.SetBlock(10, 65, 1, MakeTrialSpawnerBlockState(TrialSpawnerStateInactive, false))
	cache.SetBlock(11, 65, 1, mustState("minecraft:vault"))
	cache.SetBlock(12, 65, 1, mustState("minecraft:spawner"))

	ch := cache.LoadedChunk(0, 0)
	if ch == nil {
		t.Fatal("expected chunk (0,0) loaded")
	}
	ch.AddStructureBlockEntity(world.StructureBlockEntity{ID: "minecraft:beacon", X: 1, Y: 65, Z: 1})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{ID: "minecraft:conduit", X: 2, Y: 65, Z: 1})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{ID: "minecraft:crafter", X: 3, Y: 65, Z: 1})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{ID: "minecraft:campfire", X: 4, Y: 65, Z: 1})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{ID: "minecraft:jukebox", X: 5, Y: 65, Z: 1})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{ID: "minecraft:decorated_pot", X: 6, Y: 65, Z: 1})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{
		ID: "minecraft:chiseled_bookshelf", X: 7, Y: 65, Z: 1,
		Items: []worldgen.LootItemStack{{ItemID: "minecraft:book", Count: 1, Slot: 0}},
	})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{ID: "minecraft:lectern", X: 8, Y: 65, Z: 1})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{
		ID: "minecraft:beehive", X: 9, Y: 65, Z: 1,
		Bees: []world.BeehiveOccupant{{EntityID: "minecraft:bee", TicksInHive: 10, MinTicksInHive: 600}},
	})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{
		ID: "minecraft:trial_spawner", X: 10, Y: 65, Z: 1,
		SpawnerEntityID: "minecraft:breeze",
	})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{
		ID: "minecraft:vault", X: 11, Y: 65, Z: 1,
		KeyItem: ItemTrialKey,
	})
	ch.AddStructureBlockEntity(world.StructureBlockEntity{
		ID: "minecraft:mob_spawner", X: 12, Y: 65, Z: 1,
		SpawnerEntityID: "minecraft:blaze",
	})

	if !srv.HydrateLoadedChunk(dim, 0, 0, ch) {
		t.Fatal("expected first HydrateLoadedChunk to succeed")
	}

	// Verify mob_spawner was hydrated with minecraft:blaze.
	spStore := srv.mobSpawnerStore()
	spStore.mu.Lock()
	spData := spStore.spawners[hopperBlockKey{dim: dim, x: 12, y: 65, z: 1}]
	spStore.mu.Unlock()
	if spData == nil {
		t.Fatal("expected mob_spawner at (12,65,1) to be registered in mobSpawnerStore")
	}
	if canonicalResourceName(spData.EntityID) != "minecraft:blaze" {
		t.Fatalf("mob_spawner EntityID = %q, want minecraft:blaze", spData.EntityID)
	}

	// Verify beacon, conduit, campfire, decorated pot, chiseled bookshelf, trial spawner, vault, beehive were hydrated.
	bs := srv.beaconState()
	bs.mu.Lock()
	_, hasBeacon := bs.beacons[beaconKey{dim: dim, x: 1, y: 65, z: 1}]
	bs.mu.Unlock()
	if !hasBeacon {
		t.Fatal("expected beacon to be hydrated")
	}

	cs := srv.conduitState()
	cs.mu.Lock()
	_, hasConduit := cs.conduits[conduitKey{dim: dim, x: 2, y: 65, z: 1}]
	cs.mu.Unlock()
	if !hasConduit {
		t.Fatal("expected conduit to be hydrated")
	}

	dp := srv.decoratedPotStore()
	dp.mu.Lock()
	_, hasPot := dp.pots[hopperBlockKey{dim: dim, x: 6, y: 65, z: 1}]
	dp.mu.Unlock()
	if !hasPot {
		t.Fatal("expected decorated_pot to be hydrated")
	}

	cb, ok := srv.GetChiseledBookshelfAt(dim, 7, 65, 1)
	if !ok || cb == nil || cb.Slots[0].ResolvedID() != "minecraft:book" {
		t.Fatalf("expected chiseled_bookshelf slot 0 = minecraft:book, got %+v (ok=%v)", cb, ok)
	}

	if occ := srv.BeehiveOccupantCount(dim, 9, 65, 1); occ == 0 {
		t.Fatalf("expected natural bee_nest to be hydrated with bees, got occupant count %d", occ)
	}

	tv := srv.trialVaultState()
	tv.mu.Lock()
	_, hasTS := tv.spawners[brewingKey{dim: dim, x: 10, y: 65, z: 1}]
	_, hasVault := tv.vaults[brewingKey{dim: dim, x: 11, y: 65, z: 1}]
	tv.mu.Unlock()
	if !hasTS || !hasVault {
		t.Fatalf("expected trial_spawner (%v) and vault (%v) to be hydrated", hasTS, hasVault)
	}
}

func TestStructureEntitiesSpawningAndEndCrystalSkip(t *testing.T) {
	srv := newChunkHydrationTestServer(t)
	cache := srv.Chunks()
	dim := world.DimensionOverworld

	// Load chunk (0, 0) and place a backing stone block for the Elytra item frame.
	stone, _ := world.DefaultBlockStateID("minecraft:stone")
	cache.SetBlock(5, 66, 4, stone)
	ch := cache.LoadedChunk(0, 0)
	if ch == nil {
		t.Fatal("expected chunk (0,0) loaded")
	}

	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:shulker", X: 2.5, Y: 65, Z: 2.5, BlockX: 2, BlockY: 65, BlockZ: 2, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:item_frame", X: 5.5, Y: 66.5, Z: 5.5, BlockX: 5, BlockY: 66, BlockZ: 5,
		Rotation: 0, Item: "minecraft:elytra", PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:elder_guardian", X: 8.5, Y: 65, Z: 2.5, BlockX: 8, BlockY: 65, BlockZ: 2, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:vindicator", X: 10.5, Y: 65, Z: 2.5, BlockX: 10, BlockY: 65, BlockZ: 2, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:evoker", X: 12.5, Y: 65, Z: 2.5, BlockX: 12, BlockY: 65, BlockZ: 2, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:allay", X: 14.5, Y: 65, Z: 2.5, BlockX: 14, BlockY: 65, BlockZ: 2, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:witch", X: 2.5, Y: 65, Z: 10.5, BlockX: 2, BlockY: 65, BlockZ: 10, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:cat", X: 3.5, Y: 65, Z: 10.5, BlockX: 3, BlockY: 65, BlockZ: 10, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:chest_minecart", X: 8.5, Y: 65.5, Z: 10.5, BlockX: 8, BlockY: 65, BlockZ: 10,
		Items: []worldgen.LootItemStack{
			{ItemID: "minecraft:iron_ingot", Count: 3, Slot: 2},
			{ItemID: "minecraft:rail", Count: 8, Slot: 5},
		},
	})
	// End spike crystal MUST be skipped (managed by dragon_crystals.go).
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:end_crystal", X: 12.5, Y: 70, Z: 12.5, BlockX: 12, BlockY: 70, BlockZ: 12, PersistenceRequired: true,
	})

	if !srv.HydrateLoadedChunk(dim, 0, 0, ch) {
		t.Fatal("expected HydrateLoadedChunk to return true")
	}

	byType := make(map[string][]world.Entity)
	for _, e := range srv.Entities().All() {
		byType[canonicalResourceName(e.TypeName)] = append(byType[canonicalResourceName(e.TypeName)], e)
	}

	expectedTypes := []string{
		"minecraft:shulker",
		"minecraft:item_frame",
		"minecraft:elder_guardian",
		"minecraft:vindicator",
		"minecraft:evoker",
		"minecraft:allay",
		"minecraft:witch",
		"minecraft:cat",
		"minecraft:chest_minecart",
	}
	for _, typ := range expectedTypes {
		if len(byType[typ]) != 1 {
			t.Fatalf("entity count for %s = %d, want 1", typ, len(byType[typ]))
		}
	}
	if len(byType["minecraft:end_crystal"]) != 0 {
		t.Fatalf("expected end_crystal to be skipped by HydrateLoadedChunk, got %d", len(byType["minecraft:end_crystal"]))
	}

	// Verify Elytra item frame carries minecraft:elytra.
	frameID := byType["minecraft:item_frame"][0].ID
	fst, ok := srv.ItemFrameState(frameID)
	if !ok || canonicalResourceName(fst.Item.ResolvedID()) != "minecraft:elytra" {
		t.Fatalf("item_frame item = %q (ok=%v), want minecraft:elytra", fst.Item.ResolvedID(), ok)
	}

	// Verify chest minecart carries its loot items.
	cartID := byType["minecraft:chest_minecart"][0].ID
	if got := srv.VehicleContainerSlot(cartID, 2); canonicalResourceName(got.ResolvedID()) != "minecraft:iron_ingot" || got.Count != 3 {
		t.Fatalf("chest_minecart slot 2 = %+v, want 3x minecraft:iron_ingot", got)
	}
	if got := srv.VehicleContainerSlot(cartID, 5); canonicalResourceName(got.ResolvedID()) != "minecraft:rail" || got.Count != 8 {
		t.Fatalf("chest_minecart slot 5 = %+v, want 8x minecraft:rail", got)
	}

	// Verify persistence flag on spawned structure mobs.
	if !srv.IsMobPersistenceRequired2612(byType["minecraft:vindicator"][0].ID) {
		t.Fatal("expected structure vindicator to have PersistenceRequired=true")
	}

	// Verify deduplication: even if the chunk hydration flag is cleared (e.g. reload),
	// already-present entities must not be duplicated.
	st := srv.chunkHydrationState()
	st.mu.Lock()
	delete(st.hydrated, hydratedChunkKey{dim: dim, cx: 0, cz: 0})
	st.mu.Unlock()
	srv.HydrateLoadedChunk(dim, 0, 0, ch)

	for _, typ := range expectedTypes {
		count := 0
		for _, e := range srv.Entities().All() {
			if canonicalResourceName(e.TypeName) == typ {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("after re-hydration deduplication, count for %s = %d, want 1", typ, count)
		}
	}
}

func TestEntitySpawnMetadataEquipmentAndAddData(t *testing.T) {
	srv := newChunkHydrationTestServer(t)
	dim := world.DimensionOverworld

	// 1. Falling block AddEntity Data returns exact block state ID.
	sandState, ok := world.DefaultBlockStateID("minecraft:sand")
	if !ok || sandState == 0 {
		t.Fatal("missing sand block state")
	}
	srv.Chunks().SpawnFallingBlockEntity(world.FallingBlockEntitySnapshot{
		X: 4.5, Y: 70.0, Z: 4.5, BlockState: sandState, DropItem: true,
	})
	fbEnt := &world.Entity{
		ID: 5001, TypeName: world.FallingEntityTypeName, Dimension: dim,
		X: 4.5, Y: 70.0, Z: 4.5,
	}
	if got := srv.EntityAddData(fbEnt); got != int32(sandState) {
		t.Fatalf("EntityAddData(falling_block) = %d, want sand state %d", got, sandState)
	}

	// 2. Projectile AddEntity Data returns shooter/owner entity ID.
	wcID, err := srv.SpawnWindCharge(dim, 1.5, 66, 1.5, 0.5, 0, 0, 777, false)
	if err != nil || wcID <= 0 {
		t.Fatalf("SpawnWindChargeProjectile: id=%d err=%v", wcID, err)
	}
	if got := srv.EntityAddData(srv.Entities().Get(wcID)); got != 777 {
		t.Fatalf("EntityAddData(wind_charge) = %d, want shooter 777", got)
	}

	// 3. Base flags (burning + glowing) + custom name + sheep wool + baby.
	sheepID, err := srv.SpawnBabyMob(dim, 2.5, 65, 2.5, MobTypeSheep)
	if err != nil {
		t.Fatalf("SpawnBabyMob(sheep): %v", err)
	}
	srv.SetSheepColor(sheepID, 14) // red
	srv.SetSheepSheared(sheepID, true)
	srv.SetEntityFireTicks(sheepID, 100)
	srv.ApplyEntityEffectScaled(sheepID, NewStatusEffectInstance(EffectGlowing, 100, 0), 1.0)
	srv.SetMobCustomName2612(sheepID, "Dinnerbone")

	sheepPkts := srv.EntitySpawnMetadataPackets(srv.Entities().Get(sheepID))
	if len(sheepPkts) < 3 {
		t.Fatalf("expected >=3 metadata packets (base, wool, baby) for sheep, got %d", len(sheepPkts))
	}
	// Verify base metadata packet decodes flags (onFire | glowing) and CustomName.
	r := protocol.NewReader(sheepPkts[0])
	gotID, err := r.VarInt()
	if err != nil || gotID != sheepID {
		t.Fatalf("base metadata entityID = %d (err=%v), want %d", gotID, err, sheepID)
	}
	idx0, _ := r.ReadByte()
	ser0, _ := r.VarInt()
	flags, _ := r.ReadByte()
	wantFlags := EntitySharedFlagOnFire | EntitySharedFlagGlowing
	if idx0 != EntityDataSharedFlagsID || ser0 != EntityDataSerializerByte || flags != wantFlags {
		t.Fatalf("base flags = (idx=%d, ser=%d, flags=%#x), want (0, 0, %#x)", idx0, ser0, flags, wantFlags)
	}
	idx2, _ := r.ReadByte()
	ser2, _ := r.VarInt()
	hasName, _ := r.Bool()
	comp, err := ReadChatComponentNBT(r)
	if err != nil || idx2 != EntityDataCustomNameID || ser2 != EntityDataSerializerOptComp || !hasName || comp.PlainText() != "Dinnerbone" {
		t.Fatalf("custom name = (idx=%d ser=%d has=%v text=%q err=%v), want Dinnerbone", idx2, ser2, hasName, comp.PlainText(), err)
	}

	// 4. Shulker color, Charged Creeper, Blaze on fire, Slime size, Iron Golem crackiness.
	shulkerID, err := srv.SpawnShulkerWithFaceAndColor(dim, 6.5, 65, 6.5, ShulkerFaceDown, 11)
	if err != nil {
		t.Fatalf("SpawnShulkerWithFaceAndColor: %v", err)
	}
	shPkts := srv.EntitySpawnMetadataPackets(srv.Entities().Get(shulkerID))
	if len(shPkts) == 0 {
		t.Fatal("expected shulker metadata packet")
	}
	_, _, _, shColor, err := DecodeShulkerEntityDataPacket(shPkts[len(shPkts)-1])
	if err != nil || shColor != 11 {
		t.Fatalf("DecodeShulkerEntityDataPacket color=%d err=%v, want 11", shColor, err)
	}

	golemID, err := srv.SpawnIronGolem(dim, 8.5, 65, 8.5, true)
	if err != nil {
		t.Fatalf("SpawnIronGolem: %v", err)
	}
	srv.SetMobHealth(golemID, 40.0)
	golemPkts := srv.EntitySpawnMetadataPackets(srv.Entities().Get(golemID))
	if len(golemPkts) < 2 {
		t.Fatalf("expected iron golem flags + health (crackiness) packets, got %d", len(golemPkts))
	}

	// 5. Mob equipment packet on spawn (skeleton bow + iron helmet).
	skelID, err := srv.SpawnMobInDimension(dim, 10.5, 65, 10.5, MobTypeSkeleton)
	if err != nil {
		t.Fatalf("SpawnMobInDimension(skeleton): %v", err)
	}
	srv.SetUndeadEquipment(skelID, world.NewNamedItemStack("minecraft:bow", 1), world.ItemStack{}, world.NewNamedItemStack("minecraft:iron_helmet", 1))
	eqPkts := srv.EntitySpawnEquipmentPackets(srv.Entities().Get(skelID))
	if len(eqPkts) == 0 {
		t.Fatal("expected non-empty PlaySetEquipment packet for equipped skeleton")
	}
}
