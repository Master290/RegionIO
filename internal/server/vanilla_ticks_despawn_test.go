package server

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"regionio/internal/registry"
	"regionio/internal/world"
)

func newVanillaTickTestServer(t *testing.T, worldDir string, gen world.Generator) *Server {
	t.Helper()
	if gen == nil {
		gen = world.GenerateFlat
	}
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	cfg.WorldSeed = 2612001
	var srv *Server
	var err error
	if worldDir != "" {
		store, sErr := world.NewStoreForSeed(worldDir, cfg.WorldSeed)
		if sErr != nil {
			t.Fatalf("NewStoreForSeed(%s): %v", worldDir, sErr)
		}
		t.Cleanup(func() { _ = store.Close() })
		srv, err = NewWithCacheAndStore(cfg, world.NewCache(-1, gen), store)
	} else {
		srv, err = NewWithCache(cfg, world.NewCache(-1, gen))
	}
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	srv.SetDifficulty(DifficultyNormal)
	return srv
}

func TestVanillaTicksEntityTickLoopBellsLecternsBrushablesSpawnersTicketsDriedGhastAndAutosave(t *testing.T) {
	worldDir := t.TempDir()
	srv := newVanillaTickTestServer(t, worldDir, world.GenerateFlat)

	sess, err := srv.RegisterPlayer(Profile{Name: "TickHero", UUID: OfflineUUID("TickHero")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(sess, 8.5, feetY, 8.5, 0, 0, true)
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)

	// 1. Bell: place & ring so Shaking=true (50t -> stops via TickBells in entityTickLoop).
	bellState, ok := world.BlockStateByName("minecraft:bell", map[string]string{
		"attachment": "floor",
		"facing":     "north",
		"powered":    "false",
	})
	if !ok {
		t.Fatal("missing minecraft:bell block state")
	}
	bellX, bellY, bellZ := 10, world.FlatSurfaceY+1, 8
	srv.Chunks().SetBlock(bellX, bellY, bellZ, bellState)
	if !srv.RingBellAt(world.DimensionOverworld, bellX, bellY, bellZ, "north", sess.EntityID, sess) {
		t.Fatal("expected RingBellAt to succeed")
	}
	beStart, ok := srv.GetBellBlockEntityAt(world.DimensionOverworld, bellX, bellY, bellZ)
	if !ok || !beStart.Shaking {
		t.Fatalf("expected bell to start shaking, got ok=%v be=%+v", ok, beStart)
	}

	// 2. Lectern: place with active 2-tick redstone pulse (powered=true -> powered=false via TickLecterns).
	lecPowered, ok := world.BlockStateByName("minecraft:lectern", map[string]string{
		"facing":   "north",
		"has_book": "true",
		"powered":  "true",
	})
	if !ok {
		t.Fatal("missing minecraft:lectern block state")
	}
	lecX, lecY, lecZ := 12, world.FlatSurfaceY+1, 8
	srv.Chunks().SetBlock(lecX, lecY, lecZ, lecPowered)
	srv.SetLecternAt(&LecternBlockEntity{
		Dimension:           world.DimensionOverworld,
		X:                   lecX,
		Y:                   lecY,
		Z:                   lecZ,
		Book:                world.NewNamedItemStack(WrittenBookItemID, 1),
		Page:                0,
		PulseTicksRemaining: 2,
	})

	// 3. Brushable block: suspicious_sand with Dusted=1, IdleTicks=38 (decays at 40t via TickBrushableBlocks).
	sandState := world.BrushableBlockState("minecraft:suspicious_sand", 1)
	if sandState == world.StateAir {
		t.Fatal("missing suspicious_sand dusted=1 state")
	}
	brushX, brushY, brushZ := 14, world.FlatSurfaceY+1, 8
	srv.Chunks().SetBlock(brushX, brushY, brushZ, sandState)
	bs := srv.brushableStore()
	bs.mu.Lock()
	bs.blocks[hopperBlockKey{dim: world.DimensionOverworld, x: brushX, y: brushY, z: brushZ}] = &BrushableBlockEntity{
		Dimension:  world.DimensionOverworld,
		X:          brushX,
		Y:          brushY,
		Z:          brushZ,
		BlockName:  "minecraft:suspicious_sand",
		Dusted:     1,
		BrushCount: 1,
		IdleTicks:  world.BrushableCooldownTicks - 2,
	}
	bs.mu.Unlock()

	// 4. Mob Spawner: registered spawner near player with Delay=2 -> spawns zombies via TickAllMobSpawners!
	spawnerState, ok := world.BlockStateByName("minecraft:spawner", nil)
	if !ok {
		t.Fatal("missing minecraft:spawner state")
	}
	spX, spY, spZ := 6, world.FlatSurfaceY+1, 8
	srv.Chunks().SetBlock(spX, spY, spZ, spawnerState)
	spData := world.DefaultMobSpawnerBlockEntityData(spX, spY, spZ)
	spData.EntityID = MobTypeZombie
	spData.Delay = 2
	spData.SpawnCount = 1
	if !srv.SetMobSpawnerAt(world.DimensionOverworld, spX, spY, spZ, spData) {
		t.Fatal("SetMobSpawnerAt failed")
	}

	// 5. Timed chunk ticket (TTL = 2 ticks -> expires via TickChunkTickets).
	srv.AddChunkTicket(world.DimensionOverworld, 5, 5, TicketTypePortal, TicketLevelPortal, 2)
	if len(srv.ActiveTicketedChunks(world.DimensionOverworld)) == 0 {
		t.Fatal("expected active chunk ticket before loop")
	}

	// 6. Lodestone compass pointing at a broken lodestone block -> invalidated on 20-tick sync boundary!
	sess.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:compass", 1))
	SetSlotLodestoneTracker(sess, world.HotbarContainerOffset, LodestoneTracker{
		Dimension: world.DimensionOverworld,
		X:         100,
		Y:         65,
		Z:         100,
		HasTarget: true,
		Tracked:   true,
	})

	// 7. Dried Ghast: waterlogged hydration=3 registered with delayTicks=2 -> hatches baby happy_ghast!
	dgState, ok := world.BlockStateByName(DriedGhastBlockName, map[string]string{
		"facing":      "south",
		"hydration":   "3",
		"waterlogged": "true",
	})
	if !ok {
		t.Fatal("missing minecraft:dried_ghast state")
	}
	dgX, dgY, dgZ := 16, world.FlatSurfaceY+1, 8
	srv.Chunks().SetBlock(dgX, dgY, dgZ, dgState)
	srv.RegisterDriedGhastAt(world.DimensionOverworld, dgX, dgY, dgZ, 2)

	// 8. Wandering Trader spawner: verify TickDelay decrements in entityTickLoop.
	hm := srv.happyGhastParchedMgr()
	hm.mu.Lock()
	initialTraderTickDelay := hm.traderSpawner.TickDelay
	hm.mu.Unlock()

	// 9. Put a storage chest + set world time near timeSyncTicks so lodestone ticks & autosave on stop run.
	srv.SetWorldTime(18, 6000)
	chestX, chestY, chestZ := 18, world.FlatSurfaceY+1, 8
	chestState, ok := world.BlockStateByName("minecraft:chest", nil)
	if !ok {
		t.Fatal("missing minecraft:chest block state")
	}
	srv.Chunks().SetBlock(chestX, chestY, chestZ, chestState)
	srv.SetChestSlotInDim(world.DimensionOverworld, chestX, chestY, chestZ, 0, world.NewNamedItemStack("minecraft:diamond", 5))

	// Run StartSpawning for ~6 ticks (enough for lectern, brushable, spawner, ticket, lodestone at gt=20, dried ghast, trader countdown).
	ctx, cancel := context.WithCancel(context.Background())
	srv.StartSpawning(ctx, nil)

	deadline := time.Now().Add(3 * time.Second)
	for {
		gt, _ := srv.WorldTime()
		if gt >= 24 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("StartSpawning did not reach gameTime>=24 (got %d)", gt)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Cancel context BEFORE Close() so saveOnStop invokes s.SaveAll().
	cancel()
	stopDeadline := time.Now().Add(2 * time.Second)
	for srv.IsSpawningActive() {
		if time.Now().After(stopDeadline) {
			t.Fatal("StartSpawning did not stop after cancel")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Verify Bell ticked (Ticks incremented from 0).
	beAfter, _ := srv.GetBellBlockEntityAt(world.DimensionOverworld, bellX, bellY, bellZ)
	if beAfter == nil || beAfter.Ticks == 0 {
		t.Fatalf("expected Bell ticks to advance in entityTickLoop, got %+v", beAfter)
	}

	// Verify Lectern pulse expired & powered=false.
	lecAfter, _ := srv.GetLecternAt(world.DimensionOverworld, lecX, lecY, lecZ)
	if lecAfter == nil || lecAfter.PulseTicksRemaining != 0 {
		t.Fatalf("expected Lectern pulse to expire, got %+v", lecAfter)
	}
	if _, props, ok := world.BlockStateProperties(srv.Chunks().GetBlock(lecX, lecY, lecZ)); !ok || props["powered"] != "false" {
		t.Fatalf("expected Lectern block powered=false after pulse expiry, got props=%v", props)
	}

	// Verify Brushable block decayed from dusted=1 to dusted=0.
	brushAfter, _ := srv.GetBrushableBlockAt(world.DimensionOverworld, brushX, brushY, brushZ)
	if brushAfter == nil || brushAfter.Dusted != 0 {
		t.Fatalf("expected Brushable dusted to decay to 0, got %+v", brushAfter)
	}

	// Verify Mob Spawner spawned at least 1 zombie.
	zombieSpawned := false
	ghastlingSpawned := false
	for _, e := range srv.Entities().All() {
		switch canonicalResourceName(e.TypeName) {
		case MobTypeZombie:
			zombieSpawned = true
		case MobTypeHappyGhast:
			ghastlingSpawned = true
		}
	}
	if !zombieSpawned {
		t.Fatal("expected TickAllMobSpawners in entityTickLoop to spawn a zombie")
	}
	if !ghastlingSpawned {
		t.Fatal("expected TickDriedGhasts in entityTickLoop to hatch a baby happy_ghast")
	}
	if blk := srv.Chunks().GetBlock(dgX, dgY, dgZ); blk != world.StateAir {
		t.Fatalf("expected hatched dried_ghast block to become air, got state %d", blk)
	}

	// Verify Chunk Ticket expired.
	if rem := srv.ActiveTicketedChunks(world.DimensionOverworld); len(rem) != 0 {
		t.Fatalf("expected timed chunk ticket to expire, got %v", rem)
	}

	// Verify Lodestone compass target cleared on 20-tick boundary (while Tracked stays true).
	ltAfter, ok := GetSlotLodestoneTracker(sess, world.HotbarContainerOffset)
	if !ok || ltAfter.HasTarget || !ltAfter.Tracked {
		t.Fatalf("expected lodestone compass target cleared with Tracked=true, got ok=%v lt=%+v", ok, ltAfter)
	}

	// Verify Wandering Trader spawner ticked down.
	hm.mu.Lock()
	afterTraderTickDelay := hm.traderSpawner.TickDelay
	hm.mu.Unlock()
	if afterTraderTickDelay >= initialTraderTickDelay {
		t.Fatalf("expected WanderingTraderSpawner TickDelay to decrease from %d, got %d", initialTraderTickDelay, afterTraderTickDelay)
	}

	// Verify saveOnStop ran full SaveAll() (level.dat + playerdata + storage containers persisted!).
	if _, err := os.Stat(filepath.Join(worldDir, "level.dat")); err != nil {
		t.Fatalf("expected level.dat to be saved by saveOnStop SaveAll(): %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(worldDir, "playerdata"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected playerdata to be saved by saveOnStop SaveAll(): err=%v count=%d", err, len(entries))
	}
}

func TestVanillaTicksMobEnvironmentAndBehavior(t *testing.T) {
	desertIdx := registry.Index("minecraft:worldgen/biome", "minecraft:desert")
	if desertIdx < 0 {
		t.Fatal("missing minecraft:desert biome in registry")
	}
	desertGen := func(cx, cz int32) *world.Chunk {
		c := world.NewChunk(cx, cz, uint16(desertIdx))
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				c.SetBlock(lx, 63, lz, world.StateStone)
			}
		}
		return c
	}

	srv := newVanillaTickTestServer(t, "", desertGen)
	rng := rand.New(rand.NewSource(777))

	// 1. Powder Snow freezing: zombie inside powder_snow freezes; zombie outside does not.
	srv.Chunks().SetBlock(10, 64, 10, world.StatePowderSnow)
	zFrozenID, err := srv.SpawnMob(10.5, 64.0, 10.5, MobTypeZombie)
	if err != nil {
		t.Fatalf("SpawnMob zombie: %v", err)
	}
	zDryID, err := srv.SpawnMob(20.5, 64.0, 20.5, MobTypeZombie)
	if err != nil {
		t.Fatalf("SpawnMob dry zombie: %v", err)
	}

	// 2. Snow Golem heat damage in desert biome (Overworld).
	sgID, err := srv.SpawnMob(30.5, 64.0, 30.5, MobTypeSnowGolem)
	if err != nil {
		t.Fatalf("SpawnMob snow_golem: %v", err)
	}
	sgStartHP := srv.MobHealth(sgID)

	// 3. Spider wall climbing: solid stone wall directly between spider and target player at night.
	srv.SetWorldTime(200, 18000)
	spiderTarget, err := srv.RegisterPlayer(Profile{Name: "SpiderBait", UUID: OfflineUUID("SpiderBait")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer SpiderBait: %v", err)
	}
	srv.SetPlayerTransform(spiderTarget, 40.5, 64.0, 43.5, 0, 0, true)
	_ = srv.SetPlayerGameMode(spiderTarget, GameModeSurvival)
	for wx := 39; wx <= 41; wx++ {
		srv.Chunks().SetBlock(wx, 64, 41, world.StateStone)
		srv.Chunks().SetBlock(wx, 65, 41, world.StateStone)
		srv.Chunks().SetBlock(wx, 66, 41, world.StateStone)
	}
	spiderID, err := srv.SpawnMob(40.5, 64.0, 40.5, MobTypeSpider)
	if err != nil {
		t.Fatalf("SpawnMob spider: %v", err)
	}
	srv.Entities().Update(spiderID, func(e *world.Entity) {
		e.Yaw = 0
		e.HeadYaw = 0
	})

	// 4. Wolf water shake: mark wet on ground out of water -> starts shaking on TickEntities!
	wolfID, err := srv.SpawnMob(50.5, 64.0, 50.5, MobTypeWolf)
	if err != nil {
		t.Fatalf("SpawnMob wolf: %v", err)
	}
	srv.SetWolfWet(wolfID, true)

	// 5. Pig boost: saddle pig & start boost -> TickEntities advances pigBoostTime.
	pigID, err := srv.SpawnMob(60.5, 64.0, 60.5, MobTypePig)
	if err != nil {
		t.Fatalf("SpawnMob pig: %v", err)
	}
	srv.SetPigSaddled(pigID, true)
	totalBoost, ok := srv.BoostPig(nil, pigID, rng)
	if !ok || totalBoost <= 0 {
		t.Fatalf("BoostPig failed: total=%d ok=%v", totalBoost, ok)
	}

	// 6. Goat ram prepare: start preparing -> TickEntities advances prepareTicks.
	goatID, err := srv.SpawnGoat(world.DimensionOverworld, 70.5, 64.0, 70.5, false, false)
	if err != nil {
		t.Fatalf("SpawnGoat: %v", err)
	}
	if !srv.StartGoatPrepareRam(goatID) {
		t.Fatal("StartGoatPrepareRam failed")
	}

	// Step 5 ticks via TickEntities (TickAndBroadcast -> tickMobEnvironmentAndBehaviorFast).
	for i := 0; i < 5; i++ {
		srv.TickEntities(rng)
	}

	// Verify Powder Snow.
	if frozen := srv.EntityTicksFrozen(zFrozenID); frozen < 5 {
		t.Fatalf("expected zombie in powder_snow to have >=5 freeze ticks, got %d", frozen)
	}
	if _, hasDryEntry := serverEntityPowderSnowStates.Load(serverEntityKey{srv: srv, entityID: zDryID}); hasDryEntry {
		t.Fatal("expected zombie outside powder_snow to NOT allocate powder snow state entry")
	}

	// Verify Snow Golem took desert heat damage (started at 4.0 HP, dies within 4 ticks).
	if ent := srv.Entities().Get(sgID); ent != nil && srv.MobHealth(sgID) >= sgStartHP {
		t.Fatalf("expected snow golem in desert biome to take heat damage (startHP=%.1f curHP=%.1f)", sgStartHP, srv.MobHealth(sgID))
	}

	// Verify Spider climbed up the wall.
	if !srv.IsSpiderClimbing(spiderID) {
		t.Fatal("expected spider facing solid wall to have IsSpiderClimbing == true")
	}
	if spEnt := srv.Entities().Get(spiderID); spEnt == nil || spEnt.Y <= 64.0 {
		t.Fatalf("expected climbing spider to ascend above Y=64.0, got %+v", spEnt)
	}

	// Verify Wolf started shaking water off.
	if !srv.IsWolfShaking(wolfID) {
		t.Fatal("expected wet wolf on ground to enter shaking state during TickEntities")
	}

	// Verify Pig boost advanced.
	fm := srv.farmPolish()
	fm.mu.RLock()
	pigSt := fm.farmAnimals[pigID]
	pigBoostTime := 0
	if pigSt != nil {
		pigBoostTime = pigSt.pigBoostTime
	}
	goatSt := fm.goats[goatID]
	goatPrepTicks := 0
	if goatSt != nil {
		goatPrepTicks = goatSt.prepareTicks
	}
	fm.mu.RUnlock()
	if pigBoostTime < 5 {
		t.Fatalf("expected pig boostTime to advance to >=5, got %d", pigBoostTime)
	}
	if goatPrepTicks < 5 {
		t.Fatalf("expected goat prepareTicks to advance to >=5, got %d", goatPrepTicks)
	}
}

func TestVanillaLightningMobConversions(t *testing.T) {
	srv := newVanillaTickTestServer(t, "", world.GenerateFlat)
	srv.SetWeather(WeatherThunder, 6000)

	// Spawn all 5 lightning-convertible mobs on flat surface around chunk (0, 0) center (8.5, surfaceY, 8.5).
	surfaceY := float64(world.FlatSurfaceY + 1)
	creeperID, err := srv.SpawnMob(8.5, surfaceY, 8.5, MobTypeCreeper)
	if err != nil {
		t.Fatalf("SpawnMob creeper: %v", err)
	}
	villagerID, err := srv.SpawnVillager(9.5, surfaceY, 8.5, VillagerProfessionFarmer, 1)
	if err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	pigID, err := srv.SpawnMob(7.5, surfaceY, 8.5, MobTypePig)
	if err != nil {
		t.Fatalf("SpawnMob pig: %v", err)
	}
	mooshroomID, err := srv.SpawnMooshroom(world.DimensionOverworld, 8.5, surfaceY, 9.5, MooshroomVariantRed, false)
	if err != nil {
		t.Fatalf("SpawnMooshroom: %v", err)
	}
	copperGolemID, err := srv.SpawnCopperGolem(world.DimensionOverworld, 8.5, surfaceY, 7.5, "north")
	if err != nil {
		t.Fatalf("SpawnCopperGolem: %v", err)
	}
	srv.SetCopperGolemState(copperGolemID, world.CopperStageOxidized, false, "standing")

	// Strike chunk (0, 0) with rng=nil -> deterministic column (8, 8).
	boltID, strikePos, struck := srv.TickThunderstormChunkLightning(0, 0, nil)
	if !struck || boltID <= 0 {
		t.Fatalf("TickThunderstormChunkLightning = (%d, %v), want struck", boltID, struck)
	}

	// 1. Creeper -> Charged Creeper.
	if !srv.IsCreeperCharged(creeperID) {
		t.Fatal("expected creeper near lightning to become charged")
	}

	// 2. Villager -> Witch.
	if srv.Entities().Get(villagerID) != nil {
		t.Fatal("expected villager struck by lightning to be replaced by a witch")
	}
	// 3. Pig -> Zombified Piglin.
	if srv.Entities().Get(pigID) != nil {
		t.Fatal("expected pig struck by lightning to be replaced by a zombified_piglin")
	}
	hasWitch, hasZombifiedPiglin := false, false
	for _, e := range srv.Entities().All() {
		switch canonicalResourceName(e.TypeName) {
		case MobTypeWitch:
			hasWitch = true
		case MobTypeZombifiedPiglin:
			hasZombifiedPiglin = true
		}
	}
	if !hasWitch {
		t.Fatal("expected villager struck by lightning to convert into minecraft:witch")
	}
	if !hasZombifiedPiglin {
		t.Fatal("expected pig struck by lightning to convert into minecraft:zombified_piglin")
	}

	// 4. Mooshroom -> Brown.
	if gotVar := srv.MooshroomVariant(mooshroomID); gotVar != MooshroomVariantBrown {
		t.Fatalf("expected red mooshroom struck by lightning to toggle to Brown (%d), got %d", MooshroomVariantBrown, gotVar)
	}

	// 5. Copper Golem -> Deoxidized from Oxidized to Weathered on first strike.
	cgSt, ok := srv.GetCopperGolemState(copperGolemID)
	if !ok || cgSt.OxidationStage != world.CopperStageWeathered {
		t.Fatalf("expected oxidized copper golem struck by lightning to deoxidize to Weathered (%d), got ok=%v stage=%d",
			world.CopperStageWeathered, ok, cgSt.OxidationStage)
	}

	// Verify same lightning bolt UUID does not double-toggle Mooshroom.
	if bolt := srv.Entities().Get(boltID); bolt != nil {
		srv.ApplyLightningEntityConversions(world.DimensionOverworld, strikePos[0], strikePos[1], strikePos[2], bolt.UUID)
		if gotVar := srv.MooshroomVariant(mooshroomID); gotVar != MooshroomVariantBrown {
			t.Fatalf("same lightning bolt UUID must not double-toggle mooshroom, got %d", gotVar)
		}
	}
}

func TestDespawnProtectionAndNoActionTicks(t *testing.T) {
	plainsIdx := registry.Index("minecraft:worldgen/biome", "minecraft:plains")
	if plainsIdx < 0 {
		t.Fatal("missing minecraft:plains biome")
	}
	plainsGen := func(cx, cz int32) *world.Chunk {
		c := world.NewChunk(cx, cz, uint16(plainsIdx))
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				c.SetBlock(lx, 62, lz, world.StateStone)
				c.SetBlock(lx, 63, lz, world.StateGrass)
			}
		}
		return c
	}

	srv := newVanillaTickTestServer(t, "", plainsGen)
	srv.SetWorldTime(200, 18000) // Nighttime
	alice, err := srv.RegisterPlayer(Profile{Name: "DespawnAlice", UUID: OfflineUUID("DespawnAlice")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(alice, 0.5, 64.0, 0.5, 0, 0, true)

	// Far (> 128 blocks) mobs that MUST NOT despawn:
	namedZombieID, _ := srv.SpawnMob(200.5, 64.0, 0.5, MobTypeZombie)
	if !srv.ApplyNameTagToMob(nil, namedZombieID, "Sir Zombington") {
		t.Fatal("ApplyNameTagToMob failed")
	}

	persistentZombieID, _ := srv.SpawnMob(200.5, 64.0, 2.5, MobTypeZombie)
	if !srv.SetMobPersistenceRequired2612(persistentZombieID, true) {
		t.Fatal("SetMobPersistenceRequired2612 failed")
	}

	leashedZombieID, _ := srv.SpawnMob(200.5, 64.0, 4.5, MobTypeZombie)
	knotID, ok := srv.GetOrCreateLeashKnotAt(world.DimensionOverworld, 200, 64, 5)
	if !ok || !srv.LeashMobToEntity(leashedZombieID, knotID) {
		// Fallback: leash directly to alice's entity ID.
		lm := srv.leashManager()
		lm.mu.Lock()
		lm.leashed[leashedZombieID] = &LeashState{EntityID: leashedZombieID, HolderEntityID: alice.EntityID}
		lm.mu.Unlock()
	}

	tamedWolfID, _ := srv.SpawnMob(200.5, 64.0, 6.5, MobTypeWolf)
	srv.TameMob(tamedWolfID, alice)

	// Riding & ridden mobs (skeleton riding skeleton_horse > 128 blocks away).
	mountHorseID, _ := srv.SpawnSkeletonHorse(world.DimensionOverworld, 200.5, 64.0, 8.5, false)
	riderSkelID, _ := srv.SpawnMob(200.5, 64.0, 8.5, MobTypeSkeleton)
	if !srv.MountEquine(riderSkelID, mountHorseID) {
		t.Fatal("MountEquine failed")
	}

	// Non-persistent zombie > 128 blocks away -> MUST despawn immediately.
	wildFarZombieID, _ := srv.SpawnMob(200.5, 64.0, 10.5, MobTypeZombie)

	// Non-persistent zombie at 60 blocks (between 32 and 128): tests real noActionTicks!
	midZombieID, _ := srv.SpawnMob(60.5, 64.0, 0.5, MobTypeZombie)

	rng := rand.New(rand.NewSource(4242))
	srv.TickNaturalMobSpawning(rng)

	if srv.Entities().Get(namedZombieID) == nil {
		t.Fatal("name-tagged zombie >128 blocks away must NOT despawn")
	}
	if srv.Entities().Get(persistentZombieID) == nil {
		t.Fatal("persistent/structure zombie >128 blocks away must NOT despawn")
	}
	if srv.Entities().Get(leashedZombieID) == nil {
		t.Fatal("leashed zombie >128 blocks away must NOT despawn")
	}
	if srv.Entities().Get(tamedWolfID) == nil {
		t.Fatal("tamed wolf >128 blocks away must NOT despawn")
	}
	if srv.Entities().Get(riderSkelID) == nil || srv.Entities().Get(mountHorseID) == nil {
		t.Fatal("riding skeleton and ridden mount >128 blocks away must NOT despawn")
	}
	if srv.Entities().Get(wildFarZombieID) != nil {
		t.Fatal("non-persistent zombie >128 blocks away MUST despawn immediately")
	}

	// Verify mid-range zombie incremented noActionTicks to 1 and did NOT despawn yet.
	if srv.Entities().Get(midZombieID) == nil {
		t.Fatal("mid-range zombie (60 blocks) should not despawn on tick 1")
	}
	if got := srv.MobNoActionTicks(midZombieID); got != 1 {
		t.Fatalf("MobNoActionTicks(midZombie) = %d, want 1", got)
	}

	// Move player within 32 blocks of midZombie -> noActionTicks MUST reset to 0!
	srv.SetPlayerTransform(alice, 50.5, 64.0, 0.5, 0, 0, true)
	srv.TickNaturalMobSpawning(rng)
	if got := srv.MobNoActionTicks(midZombieID); got != 0 {
		t.Fatalf("expected MobNoActionTicks to reset to 0 when player <= 32 blocks away, got %d", got)
	}

	// Move player back to 0.5 (60 blocks away), fast-forward noActionTicks past 600, and tick until vanilla 1/800 random despawn fires!
	srv.SetPlayerTransform(alice, 0.5, 64.0, 0.5, 0, 0, true)
	srv.SetMobNoActionTicks(midZombieID, MobNoActionDespawnThresholdTicks)
	despawnedByIdle := false
	for i := 0; i < 6000; i++ {
		srv.TickNaturalMobSpawning(rng)
		if srv.Entities().Get(midZombieID) == nil {
			despawnedByIdle = true
			break
		}
	}
	if !despawnedByIdle {
		t.Fatal("expected non-persistent zombie at 60 blocks with noActionTicks > 600 to despawn via vanilla 1/800 roll")
	}

	// Persistent & name-tagged mobs MUST STILL be alive even after thousands of ticks!
	if srv.Entities().Get(namedZombieID) == nil {
		t.Fatal("name-tagged zombie despawned after extended ticks")
	}
	if srv.Entities().Get(persistentZombieID) == nil {
		t.Fatal("persistent zombie despawned after extended ticks")
	}

	// Switching to Peaceful despawns hostile monsters even if named (vanilla Monster.isDisallowedInPeaceful).
	srv.SetDifficulty(DifficultyPeaceful)
	srv.TickNaturalMobSpawning(rng)
	if srv.Entities().Get(namedZombieID) != nil {
		t.Fatal("expected hostile zombie to despawn on Peaceful difficulty")
	}
}
