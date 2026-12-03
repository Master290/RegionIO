package server

import (
	"context"
	"math"
	"math/rand"
	"testing"
	"time"

	"regionio/internal/registry"
	"regionio/internal/world"
)

func biomeIDForTest(t *testing.T, biomeName string) uint16 {
	t.Helper()
	idx := registry.Index("minecraft:worldgen/biome", biomeName)
	if idx < 0 {
		t.Fatalf("unknown biome %q in registry", biomeName)
	}
	return uint16(idx)
}

func makeFlatBiomeGenerator(biomeID uint16, surfaceY int, surfaceState uint16) world.Generator {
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

func newNaturalSpawnTestServer(t *testing.T, gen world.Generator) (*Server, *PlayerSession) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.WorldSeed = 12345
	srv, err := NewWithCache(cfg, world.NewCache(-1, gen))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	srv.SetDifficulty(DifficultyNormal)
	sess, err := srv.RegisterPlayer(Profile{Name: "Alice", UUID: OfflineUUID("Alice")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	return srv, sess
}

func injectDimensionCacheForTest(srv *Server, dim string, dt world.DimensionType, gen world.Generator) *world.Cache {
	cache := world.NewCache(-1, gen)
	cache.SetDimensionType(dt)
	ds := srv.dimState()
	ds.mu.Lock()
	ds.caches[world.NormalizeDimension(dim)] = cache
	ds.mu.Unlock()
	return cache
}

func TestNaturalSpawnerRespectsDoMobSpawningGameRule(t *testing.T) {
	srv, sess := newNaturalSpawnTestServer(t, world.GenerateFlat)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(sess, 8.5, feetY, 8.5, 0, 0, true)
	srv.SetDoMobSpawning(false)

	rng := rand.New(rand.NewSource(101))
	// Daytime check.
	srv.SetWorldTime(100, 6000)
	for i := 0; i < 10; i++ {
		if n := srv.TickNaturalMobSpawning(rng); n != 0 {
			t.Fatalf("daytime doMobSpawning=false spawned %d mobs, want 0", n)
		}
	}
	// Nighttime check.
	srv.SetWorldTime(200, 18000)
	for i := 0; i < 10; i++ {
		if n := srv.TickNaturalMobSpawning(rng); n != 0 {
			t.Fatalf("nighttime doMobSpawning=false spawned %d mobs, want 0", n)
		}
	}
	if got := srv.Entities().Count(); got != 0 {
		t.Fatalf("entity count = %d with doMobSpawning=false, want 0", got)
	}
}

func TestNaturalSpawnerPeacefulAndSpawnMonstersGameRule(t *testing.T) {
	srv, sess := newNaturalSpawnTestServer(t, world.GenerateFlat)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(sess, 8.5, feetY, 8.5, 0, 0, true)

	// Spawn a hostile zombie manually, then switch to Peaceful.
	zombieID, err := srv.SpawnMob(40.5, feetY, 8.5, MobTypeZombie)
	if err != nil || zombieID <= 0 {
		t.Fatalf("SpawnMob(zombie): id=%d err=%v", zombieID, err)
	}
	srv.SetDifficulty(DifficultyPeaceful)
	srv.SetWorldTime(100, 18000) // Midnight

	rng := rand.New(rand.NewSource(202))
	for i := 0; i < 15; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	// Existing hostile mob must be despawned on Peaceful, and no new hostile mobs may spawn.
	for _, ent := range srv.Entities().All() {
		if MobCategoryForEntityType(ent.TypeName) == MobCategoryMonster {
			t.Fatalf("found hostile mob %s (id=%d) on DifficultyPeaceful", ent.TypeName, ent.ID)
		}
	}

	// Switch to daytime on Peaceful -> passive animals MUST still spawn!
	srv.SetWorldTime(200, 6000)
	passiveSpawned := 0
	for i := 0; i < 10; i++ {
		passiveSpawned += srv.TickNaturalMobSpawning(rng)
	}
	if passiveSpawned == 0 {
		t.Fatal("expected passive animals to spawn on DifficultyPeaceful during daytime")
	}
	for _, ent := range srv.Entities().All() {
		if MobCategoryForEntityType(ent.TypeName) != MobCategoryCreature {
			t.Fatalf("unexpected non-creature %s spawned on Peaceful", ent.TypeName)
		}
	}

	// Normal difficulty with spawnMonsters=false blocks hostile mobs at night.
	srv.SetDifficulty(DifficultyNormal)
	srv.SetSpawnMonsters(false)
	srv.SetWorldTime(300, 18000)
	for i := 0; i < 15; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	for _, ent := range srv.Entities().All() {
		if MobCategoryForEntityType(ent.TypeName) == MobCategoryMonster {
			t.Fatalf("found hostile mob %s with spawnMonsters=false", ent.TypeName)
		}
	}
}

func TestNaturalSpawnerOverworldPlainsDayAndNight(t *testing.T) {
	plainsID := biomeIDForTest(t, "minecraft:plains")
	srv, sess := newNaturalSpawnTestServer(t, makeFlatBiomeGenerator(plainsID, 63, world.StateGrass))
	srv.SetPlayerTransform(sess, 8.5, 64.0, 8.5, 0, 0, true)

	rng := rand.New(rand.NewSource(303))
	// 1. Daytime: Plains creatures only (farm animals / horse / donkey).
	srv.SetWorldTime(100, 6000)
	for i := 0; i < 10; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	allowedPlainsCreatures := map[string]bool{
		MobTypeSheep:   true,
		MobTypePig:     true,
		MobTypeChicken: true,
		MobTypeCow:     true,
		MobTypeHorse:   true,
		MobTypeDonkey:  true,
	}
	dayEnts := srv.Entities().All()
	if len(dayEnts) == 0 {
		t.Fatal("expected daytime Plains creatures to spawn")
	}
	for _, ent := range dayEnts {
		if !allowedPlainsCreatures[ent.TypeName] {
			t.Fatalf("unexpected daytime Plains mob %q", ent.TypeName)
		}
		srv.Entities().Remove(ent.ID)
	}

	// 2. Nighttime: Plains monsters (zombie, skeleton, creeper, spider, enderman, witch, zombie_villager, zombie_horse+zombie).
	srv.SetWorldTime(200, 18000)
	for i := 0; i < 15; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	nightEnts := srv.Entities().All()
	if len(nightEnts) == 0 {
		t.Fatal("expected nighttime Plains monsters to spawn")
	}
	monsterCount := 0
	for _, ent := range nightEnts {
		if MobCategoryForEntityType(ent.TypeName) == MobCategoryMonster {
			monsterCount++
		}
	}
	if monsterCount == 0 {
		t.Fatalf("expected monsters at night in Plains, got %+v", nightEnts)
	}
}

func TestNaturalSpawnerDesertBiomeHuskParchedAndRabbit(t *testing.T) {
	desertID := biomeIDForTest(t, "minecraft:desert")
	srv, sess := newNaturalSpawnTestServer(t, makeFlatBiomeGenerator(desertID, 63, world.StateSand))
	srv.SetPlayerTransform(sess, 8.5, 64.0, 8.5, 0, 0, true)

	rng := rand.New(rand.NewSource(404))
	// Daytime on sand in Desert: rabbits and/or camels (never pigs/cows/sheep!).
	srv.SetWorldTime(100, 6000)
	for i := 0; i < 12; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	dayEnts := srv.Entities().All()
	if len(dayEnts) == 0 {
		t.Fatal("expected daytime Desert creatures to spawn on sand")
	}
	sawRabbit := false
	for _, ent := range dayEnts {
		if ent.TypeName != MobTypeRabbit && ent.TypeName != MobTypeCamel {
			t.Fatalf("unexpected daytime Desert creature %q (want rabbit or camel)", ent.TypeName)
		}
		if ent.TypeName == MobTypeRabbit {
			sawRabbit = true
		}
		srv.Entities().Remove(ent.ID)
	}
	if !sawRabbit {
		t.Fatal("expected at least one Desert rabbit during daytime")
	}

	// Nighttime in Desert: expect Husks and/or Parched among spawned monsters.
	srv.SetWorldTime(200, 18000)
	seenTypes := make(map[string]int)
	for i := 0; i < 25; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	for _, ent := range srv.Entities().All() {
		seenTypes[ent.TypeName]++
	}
	if seenTypes[MobTypeHusk] == 0 {
		t.Fatalf("expected Desert husks at night, saw types=%v", seenTypes)
	}
	if seenTypes[MobTypeParched] == 0 {
		t.Fatalf("expected Desert parched skeletons at night, saw types=%v", seenTypes)
	}
}

func TestNaturalSpawnerSwampSlimeMoonPhase(t *testing.T) {
	swampID := biomeIDForTest(t, "minecraft:swamp")
	// Surface at y=59 -> feet at y=60, right inside vanilla swamp slime band (50 < y < 70).
	srv, sess := newNaturalSpawnTestServer(t, makeFlatBiomeGenerator(swampID, 59, world.StateGrass))
	srv.SetPlayerTransform(sess, 8.5, 60.0, 8.5, 0, 0, true)

	// 1. New moon night (phase 4 -> dayTime = 4*24000 + 18000, moonBrightness = 0.0): ZERO slimes!
	srv.SetWorldTime(4*24000+18000, 4*24000+18000)
	rngNew := rand.New(rand.NewSource(505))
	for i := 0; i < 25; i++ {
		srv.TickNaturalMobSpawning(rngNew)
	}
	for _, ent := range srv.Entities().All() {
		if ent.TypeName == MobTypeSlime {
			t.Fatalf("slime spawned in Swamp on New Moon (phase 4) at y=%.1f", ent.Y)
		}
		srv.Entities().Remove(ent.ID)
	}

	// 2. Full moon night (phase 0 -> dayTime = 18000, moonBrightness = 1.0): slimes MUST spawn!
	srv.SetWorldTime(18000, 18000)
	rngFull := rand.New(rand.NewSource(606))
	slimeCount := 0
	for round := 0; round < 3; round++ {
		for i := 0; i < 25; i++ {
			srv.TickNaturalMobSpawning(rngFull)
		}
		for _, ent := range srv.Entities().All() {
			if ent.TypeName == MobTypeSlime {
				slimeCount++
			}
			srv.Entities().Remove(ent.ID)
		}
	}
	if slimeCount == 0 {
		t.Fatal("expected Swamp slimes to spawn on Full Moon night at y=60")
	}
}

func TestNaturalSpawnerNetherBiomesAndPotentialBudget(t *testing.T) {
	// Part A: Nether Wastes spawns ghasts, piglins, zombified_piglins, magma_cubes, endermen.
	netherWastesID := biomeIDForTest(t, "minecraft:nether_wastes")
	srv, sess := newNaturalSpawnTestServer(t, world.GenerateFlat)
	injectDimensionCacheForTest(srv, world.DimensionNether, world.NetherDimensionType,
		makeFlatBiomeGenerator(netherWastesID, 63, world.StateNetherrack))
	sess.SetDimension(world.DimensionNether)
	srv.SetPlayerTransform(sess, 8.5, 64.0, 8.5, 0, 0, true)

	rng := rand.New(rand.NewSource(707))
	seenNether := make(map[string]int)
	for i := 0; i < 30; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	allowedNetherWastes := map[string]bool{
		MobTypeGhast:            true,
		MobTypeZombifiedPiglin:  true,
		MobTypeMagmaCube:        true,
		MobTypeEnderman:         true,
		MobTypePiglin:           true,
		MobTypeStrider:          true,
		MobTypeChicken:          true, // optional baby zombified_piglin chicken jockey mount
	}
	for _, ent := range srv.Entities().All() {
		if ent.EffectiveDimension() != world.DimensionNether {
			t.Fatalf("expected Nether dimension, got %q", ent.EffectiveDimension())
		}
		if !allowedNetherWastes[ent.TypeName] {
			t.Fatalf("unexpected Nether Wastes mob %q", ent.TypeName)
		}
		seenNether[ent.TypeName]++
	}
	if seenNether[MobTypeZombifiedPiglin] == 0 || seenNether[MobTypeGhast] == 0 {
		t.Fatalf("expected zombified_piglin and ghast in Nether Wastes, saw %v", seenNether)
	}
	if seenNether[MobTypePiglin] == 0 {
		t.Fatalf("expected piglin in Nether Wastes, saw %v", seenNether)
	}

	// Part B: Warped Forest spawns endermen only and respects PotentialCalculator2612 energy budget.
	warpedID := biomeIDForTest(t, "minecraft:warped_forest")
	srvW, sessW := newNaturalSpawnTestServer(t, world.GenerateFlat)
	injectDimensionCacheForTest(srvW, world.DimensionNether, world.NetherDimensionType,
		makeFlatBiomeGenerator(warpedID, 63, world.StateNetherrack))
	sessW.SetDimension(world.DimensionNether)
	srvW.SetPlayerTransform(sessW, 8.5, 64.0, 8.5, 0, 0, true)

	// Pre-place a dense ring of endermen around the spawn annulus so the warped_forest
	// energy budget (charge=1.0, budget=0.12 -> min spacing ~8.33 blocks) blocks nearby spawns.
	for x := -56; x <= 72; x += 8 {
		for z := -56; z <= 72; z += 8 {
			_, _ = srvW.SpawnMobInDimension(world.DimensionNether, float64(x)+0.5, 64.0, float64(z)+0.5, MobTypeEnderman)
		}
	}
	beforeCount := srvW.Entities().Count()
	// Also test a clean Warped Forest with no pre-placed mobs to verify endermen spawn naturally.
	if added := srvW.TickNaturalMobSpawning(rand.New(rand.NewSource(708))); added != 0 {
		t.Fatalf("expected dense warped_forest energy budget to block spawns, got %d added (before=%d)", added, beforeCount)
	}

	srvW2, sessW2 := newNaturalSpawnTestServer(t, world.GenerateFlat)
	injectDimensionCacheForTest(srvW2, world.DimensionNether, world.NetherDimensionType,
		makeFlatBiomeGenerator(warpedID, 63, world.StateNetherrack))
	sessW2.SetDimension(world.DimensionNether)
	srvW2.SetPlayerTransform(sessW2, 8.5, 64.0, 8.5, 0, 0, true)
	rngW2 := rand.New(rand.NewSource(709))
	for i := 0; i < 15; i++ {
		srvW2.TickNaturalMobSpawning(rngW2)
	}
	entsW2 := srvW2.Entities().All()
	if len(entsW2) == 0 {
		t.Fatal("expected Warped Forest endermen to spawn when energy budget is open")
	}
	for _, ent := range entsW2 {
		if ent.TypeName != MobTypeEnderman {
			t.Fatalf("unexpected Warped Forest mob %q, want minecraft:enderman", ent.TypeName)
		}
	}
}

func TestNaturalSpawnerEndBiomeEndermen(t *testing.T) {
	endID := biomeIDForTest(t, "minecraft:the_end")
	srv, sess := newNaturalSpawnTestServer(t, world.GenerateFlat)
	injectDimensionCacheForTest(srv, world.DimensionEnd, world.EndDimensionType,
		makeFlatBiomeGenerator(endID, 63, world.StateStone))
	sess.SetDimension(world.DimensionEnd)
	srv.SetPlayerTransform(sess, 8.5, 64.0, 8.5, 0, 0, true)

	rng := rand.New(rand.NewSource(808))
	for i := 0; i < 15; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	ents := srv.Entities().All()
	if len(ents) == 0 {
		t.Fatal("expected Endermen to spawn in the End")
	}
	for _, ent := range ents {
		if ent.EffectiveDimension() != world.DimensionEnd {
			t.Fatalf("expected End dimension, got %q", ent.EffectiveDimension())
		}
		if ent.TypeName != MobTypeEnderman {
			t.Fatalf("unexpected End mob %q, want minecraft:enderman", ent.TypeName)
		}
	}
}

func TestNaturalSpawnerSafeZoneAndDespawnDistance(t *testing.T) {
	plainsID := biomeIDForTest(t, "minecraft:plains")
	srv, alice := newNaturalSpawnTestServer(t, makeFlatBiomeGenerator(plainsID, 63, world.StateGrass))
	bob, err := srv.RegisterPlayer(Profile{Name: "Bob", UUID: OfflineUUID("Bob")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(Bob): %v", err)
	}
	srv.SetPlayerTransform(alice, 0.5, 64.0, 0.5, 0, 0, true)
	srv.SetPlayerTransform(bob, 36.5, 64.0, 0.5, 0, 0, true)
	srv.SetWorldTime(200, 18000) // Night

	// Place a far hostile zombie > 128 blocks from both players (should despawn)
	// and a far passive cow > 128 blocks away (persistent creature, must NOT despawn).
	farZombieID, _ := srv.SpawnMob(220.5, 64.0, 0.5, MobTypeZombie)
	farCowID, _ := srv.SpawnMob(220.5, 64.0, 4.5, MobTypeCow)

	rng := rand.New(rand.NewSource(909))
	for i := 0; i < 20; i++ {
		srv.TickNaturalMobSpawning(rng)
	}

	if srv.Entities().Get(farZombieID) != nil {
		t.Fatalf("expected non-persistent zombie >128 blocks away (id=%d) to despawn", farZombieID)
	}
	if srv.Entities().Get(farCowID) == nil {
		t.Fatalf("expected persistent cow >128 blocks away (id=%d) to remain", farCowID)
	}

	checked := 0
	for _, ent := range srv.Entities().All() {
		if ent.ID == farCowID {
			continue
		}
		checked++
		dAlice := math.Sqrt((ent.X-0.5)*(ent.X-0.5) + (ent.Y-64.0)*(ent.Y-64.0) + (ent.Z-0.5)*(ent.Z-0.5))
		dBob := math.Sqrt((ent.X-36.5)*(ent.X-36.5) + (ent.Y-64.0)*(ent.Y-64.0) + (ent.Z-0.5)*(ent.Z-0.5))
		if dAlice < 24.0 || dBob < 24.0 {
			t.Fatalf("mob %s spawned inside 24-block safe zone (dAlice=%.2f, dBob=%.2f)", ent.TypeName, dAlice, dBob)
		}
		if dAlice > 128.0 && dBob > 128.0 {
			t.Fatalf("mob %s spawned beyond 128-block despawn sphere (dAlice=%.2f, dBob=%.2f)", ent.TypeName, dAlice, dBob)
		}
	}
	if checked == 0 {
		t.Fatal("expected mobs to spawn outside the 24-block safe zone")
	}
}

func TestNaturalSpawnerCategoryMobCapEnforcement(t *testing.T) {
	plainsID := biomeIDForTest(t, "minecraft:plains")
	srv, sess := newNaturalSpawnTestServer(t, makeFlatBiomeGenerator(plainsID, 63, world.StateGrass))
	srv.SetPlayerTransform(sess, 8.5, 64.0, 8.5, 0, 0, true)

	// 1. Daytime creature cap = 10 (1 player -> 289 chunks -> 10 * 289 / 289 = 10).
	srv.SetWorldTime(100, 6000)
	rng := rand.New(rand.NewSource(1010))
	for i := 0; i < 30; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	creatureCount := 0
	for _, ent := range srv.Entities().All() {
		if MobCategoryForEntityType(ent.TypeName) == MobCategoryCreature {
			creatureCount++
		}
	}
	if creatureCount != MobCategoryCreature.MaxInstancesPerChunk() {
		t.Fatalf("creature count = %d, want exact cap %d", creatureCount, MobCategoryCreature.MaxInstancesPerChunk())
	}

	// 2. Even with creature cap full (10/10), nighttime monsters MUST still spawn up to monster cap (70)!
	srv.SetWorldTime(200, 18000)
	for i := 0; i < 80; i++ {
		srv.TickNaturalMobSpawning(rng)
	}
	monsterCount := 0
	for _, ent := range srv.Entities().All() {
		if MobCategoryForEntityType(ent.TypeName) == MobCategoryMonster {
			monsterCount++
		}
	}
	wantMonsterCap := MobCategoryMonster.MaxInstancesPerChunk()
	// Jockey spawns can add a paired rider/mount on the final pack slot, so cap may be reached or slightly exceeded by at most 1-2 paired riders.
	if monsterCount < wantMonsterCap || monsterCount > wantMonsterCap+2 {
		t.Fatalf("monster count = %d, want at/near cap %d", monsterCount, wantMonsterCap)
	}
	// Additional ticks once at cap must spawn 0 additional mobs.
	if extra := srv.TickNaturalMobSpawning(rng); extra != 0 {
		t.Fatalf("expected 0 spawns once both creature and monster caps are full, got %d", extra)
	}
}

func TestNaturalSpawnerDifficultyEquipmentAndJockeyHooks(t *testing.T) {
	plainsID := biomeIDForTest(t, "minecraft:plains")
	srv, sess := newNaturalSpawnTestServer(t, makeFlatBiomeGenerator(plainsID, 63, world.StateGrass))
	srv.SetPlayerTransform(sess, 8.5, 64.0, 8.5, 0, 0, true)
	srv.SetDifficulty(DifficultyHard)
	// Mature world time on Full Moon -> high regional difficulty -> specialMult close to 1.0.
	srv.SetWorldTime(2_000_000, 18000)

	rng := rand.New(rand.NewSource(1111))
	for i := 0; i < 40; i++ {
		srv.TickNaturalMobSpawning(rng)
	}

	archersChecked := 0
	armoredMonsters := 0
	for _, ent := range srv.Entities().All() {
		if ent.TypeName == MobTypeSkeleton || ent.TypeName == MobTypeBogged || ent.TypeName == MobTypeParched || ent.TypeName == MobTypeStray {
			archersChecked++
			if held := srv.MobEquipment(ent.ID, EquipmentSlotMainHand).ResolvedID(); canonicalResourceName(held) != "minecraft:bow" {
				t.Fatalf("naturally spawned %s (id=%d) main hand = %q, want minecraft:bow", ent.TypeName, ent.ID, held)
			}
		}
		if !srv.MobEquipment(ent.ID, EquipmentSlotHead).IsEmpty() {
			armoredMonsters++
		}
	}
	if archersChecked == 0 {
		t.Fatal("expected at least one naturally spawned archer to verify bow equipment")
	}
	if armoredMonsters == 0 {
		t.Fatal("expected at least one Hard-difficulty monster to spawn with armor equipment")
	}

	// Verify natural zombie_horse jockey hook mounts zombie with iron_spear.
	ids, ok := srv.SpawnNaturalMobWithEquipmentAndJockey2612(
		world.DimensionOverworld, 40.5, 64.0, 40.5,
		MobTypeZombieHorse, "minecraft:plains", true, DifficultyHard, 1.0, rand.New(rand.NewSource(12)),
	)
	if !ok || len(ids) != 2 {
		t.Fatalf("SpawnNaturalMobWithEquipmentAndJockey2612(zombie_horse) = (%v, %v), want 2 entities", ids, ok)
	}
	horseID, riderID := ids[0], ids[1]
	est, hasEquine := srv.GetEquineState(horseID)
	if !hasEquine || est.RiderEntityID != riderID {
		t.Fatalf("zombie_horse equine state = (%+v, ok=%v), want RiderEntityID=%d", est, hasEquine, riderID)
	}
	if gotWeapon := canonicalResourceName(srv.MobEquipment(riderID, EquipmentSlotMainHand).ResolvedID()); gotWeapon != IronSpearItemID {
		t.Fatalf("zombie_horse rider main hand = %q, want %q", gotWeapon, IronSpearItemID)
	}
}

func TestNaturalSpawnerConcurrentRaceSafety(t *testing.T) {
	plainsID := biomeIDForTest(t, "minecraft:plains")
	srv, sess := newNaturalSpawnTestServer(t, makeFlatBiomeGenerator(plainsID, 63, world.StateGrass))
	srv.SetPlayerTransform(sess, 8.5, 64.0, 8.5, 0, 0, true)
	srv.SetWorldTime(200, 18000)

	ctx, cancel := context.WithCancel(context.Background())
	srv.StartSpawning(ctx, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		rng := rand.New(rand.NewSource(1212))
		for i := 0; i < 20; i++ {
			srv.TickNaturalMobSpawning(rng)
			time.Sleep(2 * time.Millisecond)
		}
	}()

	for i := 0; i < 40; i++ {
		srv.SetPlayerTransform(sess, 8.5+float64(i)*1.5, 64.0, 8.5+float64(i&3), float32(i*9), 0, true)
		if i%10 == 0 {
			srv.SetDifficulty(DifficultyHard)
		} else if i%10 == 5 {
			srv.SetDifficulty(DifficultyNormal)
		}
		time.Sleep(1 * time.Millisecond)
	}

	<-done
	cancel()

	deadline := time.Now().Add(2 * time.Second)
	for srv.IsSpawningActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if srv.IsSpawningActive() {
		t.Fatal("StartSpawning did not stop after context cancel")
	}
}
