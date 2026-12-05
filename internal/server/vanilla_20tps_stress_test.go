package server

import (
	"fmt"
	"math/rand"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"regionio/internal/world"
)

func isRaceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range info.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}

type stressWorldFixture struct {
	srv            *Server
	players        []*PlayerSession
	packetsSent    atomic.Int64
	owFurnacePos   [][3]int
	netherFurnPos  [][3]int
	campfirePos    [][3]int
	brewingPos     [][3]int
	hopperSrcChest [][3]int
}

func mustStressBlockState(tb testing.TB, name string, props map[string]string) uint16 {
	tb.Helper()
	st, ok := world.BlockStateByName(name, props)
	if !ok {
		tb.Fatalf("BlockStateByName(%q, %v) failed", name, props)
	}
	return st
}

func setupVanilla20TPSStressWorld(tb testing.TB) *stressWorldFixture {
	tb.Helper()

	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.WorldSeed = 2612020
	cfg.MaxPlayers = 32
	cfg.MaxViewDistance = 6

	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	tb.Cleanup(func() {
		srv.Close()
	})
	srv.SetDifficulty(DifficultyNormal)
	srv.SetWeather(WeatherClear, 1_000_000)

	f := &stressWorldFixture{srv: srv}
	// Install a flat Nether cache so steady-state 20-TPS ticks measure tick performance
	// rather than cold procedural Nether terrain generation on random-tick chunk borders.
	flatNether := world.NewCache(-1, world.GenerateFlat)
	flatNether.SetDimensionType(world.NetherDimensionType)
	ds := srv.dimState()
	ds.mu.Lock()
	ds.caches[world.DimensionNether] = flatNether
	ds.mu.Unlock()

	owCache := srv.DimensionChunks(world.DimensionOverworld)
	netherCache := srv.DimensionChunks(world.DimensionNether)
	surfaceY := world.FlatSurfaceY + 1

	// Build a safe solid netherrack floor in Nether chunks (0..2, 0..1) at surfaceY-1.
	netherrack := mustStressBlockState(tb, "minecraft:netherrack", nil)
	for x := 0; x < 48; x++ {
		for z := 0; z < 32; z++ {
			netherCache.SetBlock(x, world.FlatSurfaceY, z, netherrack)
		}
	}

	// 1. Register 20 concurrent player sessions spread across Overworld (14) + Nether (6).
	sink := func(int32, []byte) error {
		f.packetsSent.Add(1)
		return nil
	}
	f.players = make([]*PlayerSession, 0, 20)
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("StressPlayer%02d", i)
		sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, sink)
		if err != nil {
			tb.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
		srv.SetPlayerViewDistance(sess, 4)
		if i < 14 {
			cx := i % 4
			cz := i / 4
			px := float64(cx*16+6) + 0.5
			pz := float64(cz*16+6) + 0.5
			sess.SetDimension(world.DimensionOverworld)
			srv.SetPlayerTransform(sess, px, float64(surfaceY), pz, float32(i*18), 0, true)
		} else {
			ni := i - 14
			cx := ni % 3
			cz := ni / 3
			px := float64(cx*16+6) + 0.5
			pz := float64(cz*16+6) + 0.5
			sess.SetDimension(world.DimensionNether)
			srv.SetPlayerTransform(sess, px, float64(surfaceY), pz, float32(ni*45), 0, true)
		}
		srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectSpeed, 100000, 0))
		if i%3 == 0 {
			srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectRegeneration, 100000, 0))
		}
		sess.mu.Lock()
		sess.health = 18.0
		sess.foodLevel = 19
		sess.foodSaturation = 4.0
		sess.mu.Unlock()
		f.players = append(f.players, sess)
	}

	// 2. Spawn 200 mixed active mobs across Overworld and Nether:
	//    65 hostiles + 75 animals + 25 villagers + 15 golems + 20 slimes = 200 mobs.
	owHostiles := []string{
		MobTypeZombie, MobTypeSkeleton, MobTypeSpider, MobTypeCreeper,
		MobTypeEnderman, MobTypeWitch, MobTypePillager, MobTypeBreeze, MobTypeBogged,
	}
	netherHostiles := []string{
		MobTypeBlaze, MobTypePiglin, MobTypeHoglin, MobTypeWitherSkeleton, "minecraft:ghast",
	}
	animals := []string{
		MobTypeCow, MobTypePig, MobTypeSheep, MobTypeChicken, MobTypeWolf,
		MobTypeCat, MobTypeFox, MobTypeBee, MobTypeFrog, MobTypeAllay, MobTypeArmadillo,
	}
	golems := []string{MobTypeIronGolem, MobTypeSnowGolem}

	spawnedMobs := 0
	// 45 Overworld hostiles
	for i := 0; i < 45; i++ {
		mobType := owHostiles[i%len(owHostiles)]
		x := float64((i%8)*7+3) + 0.5
		z := float64((i/8)*8+3) + 0.5
		if _, err := srv.SpawnMobInDimension(world.DimensionOverworld, x, float64(surfaceY), z, mobType); err != nil {
			tb.Fatalf("SpawnMobInDimension(OW %s): %v", mobType, err)
		}
		spawnedMobs++
	}
	// 20 Nether hostiles
	for i := 0; i < 20; i++ {
		mobType := netherHostiles[i%len(netherHostiles)]
		x := float64((i%5)*8+4) + 0.5
		z := float64((i/5)*6+4) + 0.5
		y := float64(surfaceY)
		if mobType == "minecraft:ghast" {
			y = float64(surfaceY + 4)
		}
		if _, err := srv.SpawnMobInDimension(world.DimensionNether, x, y, z, mobType); err != nil {
			tb.Fatalf("SpawnMobInDimension(Nether %s): %v", mobType, err)
		}
		spawnedMobs++
	}
	// 75 Overworld animals
	for i := 0; i < 75; i++ {
		mobType := animals[i%len(animals)]
		x := float64((i%10)*6+2) + 0.5
		z := float64((i/10)*7+2) + 0.5
		y := float64(surfaceY)
		if mobType == MobTypeBee || mobType == MobTypeAllay {
			y += 1.5
		}
		if _, err := srv.SpawnMobInDimension(world.DimensionOverworld, x, y, z, mobType); err != nil {
			tb.Fatalf("SpawnMobInDimension(animal %s): %v", mobType, err)
		}
		spawnedMobs++
	}
	// 25 Villagers
	profs := []string{
		VillagerProfessionFarmer, VillagerProfessionLibrarian,
		VillagerProfessionArmorer, VillagerProfessionCleric, VillagerProfessionToolsmith,
	}
	for i := 0; i < 25; i++ {
		x := float64((i%5)*10+5) + 0.5
		z := float64((i/5)*10+5) + 0.5
		if _, err := srv.SpawnVillager(x, float64(surfaceY), z, profs[i%len(profs)], 1+(i%5)); err != nil {
			tb.Fatalf("SpawnVillager(%d): %v", i, err)
		}
		spawnedMobs++
	}
	// 15 Golems
	for i := 0; i < 15; i++ {
		mobType := golems[i%len(golems)]
		x := float64((i%5)*11+7) + 0.5
		z := float64((i/5)*11+7) + 0.5
		if _, err := srv.SpawnMobInDimension(world.DimensionOverworld, x, float64(surfaceY), z, mobType); err != nil {
			tb.Fatalf("SpawnMobInDimension(golem %s): %v", mobType, err)
		}
		spawnedMobs++
	}
	// 20 Slimes (14 Overworld slimes + 6 Nether magma cubes)
	for i := 0; i < 14; i++ {
		x := float64((i%7)*8+4) + 0.5
		z := float64((i/7)*12+10) + 0.5
		if _, err := srv.SpawnMobInDimension(world.DimensionOverworld, x, float64(surfaceY), z, MobTypeSlime); err != nil {
			tb.Fatalf("SpawnMobInDimension(slime): %v", err)
		}
		spawnedMobs++
	}
	for i := 0; i < 6; i++ {
		x := float64((i%3)*12+8) + 0.5
		z := float64((i/3)*12+8) + 0.5
		if _, err := srv.SpawnMobInDimension(world.DimensionNether, x, float64(surfaceY), z, MobTypeMagmaCube); err != nil {
			tb.Fatalf("SpawnMobInDimension(magma_cube): %v", err)
		}
		spawnedMobs++
	}
	if spawnedMobs != 200 {
		tb.Fatalf("spawnedMobs = %d, want 200", spawnedMobs)
	}

	// 3. Active block entities & world mechanics:
	// 3a. Active furnaces (4 Overworld + 2 Nether blast furnaces)
	furnaceSt := mustStressBlockState(tb, "minecraft:furnace", map[string]string{"facing": "north", "lit": "false"})
	blastSt := mustStressBlockState(tb, "minecraft:blast_furnace", map[string]string{"facing": "north", "lit": "false"})
	for i := 0; i < 4; i++ {
		fx, fy, fz := 2+i*4, surfaceY, 1
		owCache.SetBlock(fx, fy, fz, furnaceSt)
		f.owFurnacePos = append(f.owFurnacePos, [3]int{fx, fy, fz})
		srv.SetFurnaceStateInDim(world.DimensionOverworld, world.FurnaceBlockEntity{
			ID: "minecraft:furnace",
			X:  fx, Y: fy, Z: fz,
			Items: [world.FurnaceSlotCount]world.ItemStack{
				world.NewNamedItemStack("minecraft:raw_iron", 64),
				world.NewNamedItemStack("minecraft:coal", 64),
				{},
			},
		})
	}
	for i := 0; i < 2; i++ {
		fx, fy, fz := 4+i*8, surfaceY, 2
		netherCache.SetBlock(fx, fy, fz, blastSt)
		f.netherFurnPos = append(f.netherFurnPos, [3]int{fx, fy, fz})
		srv.SetFurnaceStateInDim(world.DimensionNether, world.FurnaceBlockEntity{
			ID: "minecraft:blast_furnace",
			X:  fx, Y: fy, Z: fz,
			Items: [world.FurnaceSlotCount]world.ItemStack{
				world.NewNamedItemStack("minecraft:raw_gold", 64),
				world.NewNamedItemStack("minecraft:coal", 64),
				{},
			},
		})
	}

	// 3b. Active hoppers (4 hopper chains pulling from chest above into chest below)
	chestSt := mustStressBlockState(tb, "minecraft:chest", map[string]string{"facing": "north", "type": "single", "waterlogged": "false"})
	hopperSt := mustStressBlockState(tb, "minecraft:hopper", map[string]string{"facing": "down", "enabled": "true"})
	for i := 0; i < 4; i++ {
		hx, hy, hz := 20+i*3, surfaceY+1, 2
		owCache.SetBlock(hx, hy-1, hz, chestSt)
		owCache.SetBlock(hx, hy, hz, hopperSt)
		owCache.SetBlock(hx, hy+1, hz, chestSt)
		f.hopperSrcChest = append(f.hopperSrcChest, [3]int{hx, hy + 1, hz})
		srv.SetChestSlotInDim(world.DimensionOverworld, hx, hy+1, hz, 0, world.NewNamedItemStack("minecraft:cobblestone", 64))
		srv.HopperInsertIntoHopper(world.DimensionOverworld, hx, hy, hz, world.NewNamedItemStack("minecraft:iron_nugget", 16), ItemMeta{}, "")
	}

	// 3c. Active lit campfires (4 cooking raw beef)
	campfireSt := mustStressBlockState(tb, "minecraft:campfire", map[string]string{"facing": "north", "lit": "true", "signal_fire": "false", "waterlogged": "false"})
	for i := 0; i < 4; i++ {
		cx, cy, cz := 34+i*3, surfaceY, 2
		owCache.SetBlock(cx, cy, cz, campfireSt)
		f.campfirePos = append(f.campfirePos, [3]int{cx, cy, cz})
		srv.SetCampfireState(CampfireBlockEntity{
			ID:        "minecraft:campfire",
			Dimension: world.DimensionOverworld,
			X:         cx, Y: cy, Z: cz,
			Items: [CampfireSlotCount]world.ItemStack{
				world.NewNamedItemStack("minecraft:beef", 1),
				world.NewNamedItemStack("minecraft:porkchop", 1),
			},
			CookingTime: [CampfireSlotCount]int16{600, 600, 0, 0},
		})
	}

	// 3d. Active brewing stands (2)
	brewingSt := mustStressBlockState(tb, "minecraft:brewing_stand", nil)
	for i := 0; i < 2; i++ {
		bx, by, bz := 2+i*4, surfaceY, 12
		owCache.SetBlock(bx, by, bz, brewingSt)
		f.brewingPos = append(f.brewingPos, [3]int{bx, by, bz})
		srv.SetBrewingStandState(BrewingStandBlockEntity{
			ID:        "minecraft:brewing_stand",
			Dimension: world.DimensionOverworld,
			X:         bx, Y: by, Z: bz,
			Fuel: 20,
			Items: [BrewingStandSlotCount]world.ItemStack{
				world.NewNamedItemStack("minecraft:potion", 1),
				world.NewNamedItemStack("minecraft:potion", 1),
				world.NewNamedItemStack("minecraft:potion", 1),
				world.NewNamedItemStack("minecraft:nether_wart", 16),
				world.NewNamedItemStack("minecraft:blaze_powder", 16),
			},
			PotionTypes: [3]string{"minecraft:water", "minecraft:water", "minecraft:water"},
		})
	}

	// 3e. Active Beacon on 3x3 iron_block pyramid
	ironBlockSt := mustStressBlockState(tb, "minecraft:iron_block", nil)
	beaconSt := mustStressBlockState(tb, "minecraft:beacon", nil)
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			owCache.SetBlock(14+dx, surfaceY, 14+dz, ironBlockSt)
		}
	}
	owCache.SetBlock(14, surfaceY+1, 14, beaconSt)
	srv.SetBeaconState(BeaconBlockEntity{
		ID:            "minecraft:beacon",
		Dimension:     world.DimensionOverworld,
		X:             14,
		Y:             surfaceY + 1,
		Z:             14,
		Levels:        1,
		PrimaryEffect: "minecraft:speed",
	})

	// 3f. Active Conduit in water + prismarine ring
	waterSt := mustStressBlockState(tb, "minecraft:water", map[string]string{"level": "0"})
	prismarineSt := mustStressBlockState(tb, "minecraft:prismarine", nil)
	conduitSt := mustStressBlockState(tb, "minecraft:conduit", map[string]string{"waterlogged": "true"})
	for dx := -2; dx <= 2; dx++ {
		for dy := 0; dy <= 4; dy++ {
			for dz := -2; dz <= 2; dz++ {
				if (dx == -2 || dx == 2) && (dy == 0 || dy == 4 || dz == -2 || dz == 2) {
					owCache.SetBlock(24+dx, surfaceY+dy, 14+dz, prismarineSt)
				} else {
					owCache.SetBlock(24+dx, surfaceY+dy, 14+dz, waterSt)
				}
			}
		}
	}
	owCache.SetBlock(24, surfaceY+2, 14, conduitSt)
	srv.OnConduitPlaced(world.DimensionOverworld, 24, surfaceY+2, 14)

	// 3g. Active Sculk sensor, shrieker, catalyst
	owCache.SetBlock(34, surfaceY, 14, mustStressBlockState(tb, "minecraft:sculk_sensor", nil))
	owCache.SetBlock(36, surfaceY, 14, mustStressBlockState(tb, "minecraft:sculk_shrieker", nil))
	owCache.SetBlock(38, surfaceY, 14, mustStressBlockState(tb, "minecraft:sculk_catalyst", nil))

	// 3h. Active Bell, Lectern, Brushable block, and Mob Spawner
	owCache.SetBlock(42, surfaceY, 14, mustStressBlockState(tb, "minecraft:bell", nil))
	srv.EnsureBellBlockEntityAt(world.DimensionOverworld, 42, surfaceY, 14)

	owCache.SetBlock(44, surfaceY, 14, mustStressBlockState(tb, "minecraft:lectern", map[string]string{"facing": "north", "has_book": "true", "powered": "false"}))
	owCache.SetBlock(46, surfaceY, 14, mustStressBlockState(tb, "minecraft:suspicious_sand", map[string]string{"dusted": "1"}))
	srv.PlaceBrushableBlockWithItemAt(world.DimensionOverworld, 46, surfaceY, 14, "minecraft:suspicious_sand", world.NewNamedItemStack("minecraft:emerald", 1), ItemMeta{}, "", 0)

	owCache.SetBlock(48, surfaceY, 14, mustStressBlockState(tb, "minecraft:spawner", nil))
	srv.SetMobSpawnerAt(world.DimensionOverworld, 48, surfaceY, 14, world.MobSpawnerBlockEntityData{
		X: 48, Y: surfaceY, Z: 14,
		EntityID:            MobTypeZombie,
		Delay:               60,
		MinSpawnDelay:       200,
		MaxSpawnDelay:       800,
		SpawnCount:          1,
		MaxNearbyEntities:   4, // keeps steady-state entity count bounded
		RequiredPlayerRange: 16,
		SpawnRange:          4,
	})

	// 3i. Redstone, Crops, Fire, and Nether Portal blocks
	farmlandSt := mustStressBlockState(tb, "minecraft:farmland", map[string]string{"moisture": "7"})
	wheatSt := mustStressBlockState(tb, "minecraft:wheat", map[string]string{"age": "3"})
	for x := 16; x < 24; x++ {
		for z := 20; z < 26; z++ {
			owCache.SetBlock(x, world.FlatSurfaceY, z, farmlandSt)
			owCache.SetBlock(x, surfaceY, z, wheatSt)
		}
	}
	owCache.SetBlock(20, world.FlatSurfaceY, 23, waterSt)
	owCache.SetBlock(26, surfaceY, 20, mustStressBlockState(tb, "minecraft:redstone_torch", nil))
	owCache.SetBlock(27, surfaceY, 20, mustStressBlockState(tb, "minecraft:redstone_wire", nil))
	owCache.SetBlock(28, surfaceY, 20, mustStressBlockState(tb, "minecraft:repeater", map[string]string{"facing": "west", "delay": "2", "locked": "false", "powered": "false"}))
	owCache.SetBlock(30, world.FlatSurfaceY, 20, netherrack)
	owCache.SetBlock(30, surfaceY, 20, mustStressBlockState(tb, "minecraft:fire", nil))
	_ = world.CreateNetherPortal(owCache, world.DimensionOverworld, 40, surfaceY, 24, world.PortalAxisX)

	return f
}

// replenishSteadyState keeps furnaces, hoppers, campfires, and player vitals
// active during long benchmark runs so every tick exercises live subsystem work.
func (f *stressWorldFixture) replenishSteadyState() {
	for _, pos := range f.owFurnacePos {
		f.srv.SetFurnaceStateInDim(world.DimensionOverworld, world.FurnaceBlockEntity{
			ID: "minecraft:furnace",
			X:  pos[0], Y: pos[1], Z: pos[2],
			Items: [world.FurnaceSlotCount]world.ItemStack{
				world.NewNamedItemStack("minecraft:raw_iron", 64),
				world.NewNamedItemStack("minecraft:coal", 64),
				{},
			},
		})
	}
	for _, pos := range f.netherFurnPos {
		f.srv.SetFurnaceStateInDim(world.DimensionNether, world.FurnaceBlockEntity{
			ID: "minecraft:blast_furnace",
			X:  pos[0], Y: pos[1], Z: pos[2],
			Items: [world.FurnaceSlotCount]world.ItemStack{
				world.NewNamedItemStack("minecraft:raw_gold", 64),
				world.NewNamedItemStack("minecraft:coal", 64),
				{},
			},
		})
	}
	for _, pos := range f.hopperSrcChest {
		f.srv.SetChestSlotInDim(world.DimensionOverworld, pos[0], pos[1], pos[2], 0, world.NewNamedItemStack("minecraft:cobblestone", 64))
	}
	for _, p := range f.players {
		p.mu.Lock()
		if p.health < 16.0 || p.health >= 19.5 {
			p.health = 18.0
		}
		p.foodLevel = 19
		p.foodSaturation = 4.0
		p.mu.Unlock()
	}
}

// stepFullVanilla20TPSTick runs one complete 20-TPS vanilla server tick across
// every active subsystem (time/furnaces, weather, hunger, environment, portals,
// fire, hoppers, crafters, campfires, brewing, beacons, conduits, sculk,
// entity tracker, random blocks, bells, lecterns, brushables, mob spawners).
func stepFullVanilla20TPSTick(srv *Server, rng *rand.Rand) {
	_, _ = srv.advanceWorldTime()
	srv.TickWeather(rng)
	srv.TrySkipNightBySleep()
	srv.TickChunkTickets()

	srv.TickAllPlayersHunger()
	srv.TickAllPlayersEnvironment()
	srv.TickAllPlayersBlockBreaking()
	srv.TickElytraPlayers()

	srv.TickPortals()
	srv.TickFire()
	srv.TickHoppers()
	srv.TickCrafters()
	srv.TickCampfires()
	srv.TickAllPlayersCampfireContactDamage()
	srv.TickBrewingStands()
	srv.TickBeacons()
	srv.TickConduits()
	srv.TickAllSculk()
	srv.TickCauldrons(rng)
	srv.TickJukeboxes()
	srv.TickVehicles()
	srv.TickPrimedTNT()
	srv.TickDispenserProjectiles()
	srv.TickRangedWeaponsAndProjectiles()
	srv.TickWorldBorder()

	srv.TickLingeringClouds()
	srv.TickVillagers()
	srv.TickRaids()
	srv.TickMaps()
	srv.TickExperienceOrbs()
	srv.TickTrialSpawnersAndVaults()
	srv.TickBells("")
	srv.TickBrushableBlocks()
	srv.TickLecterns()
	srv.TickAllMobSpawners(rng)
	srv.TickDriedGhasts()
	srv.TickAllPlayerStats()
	srv.TickAllPlayerDeaths()
	srv.TickAllBlockUpdates()
	_ = srv.TickRandomBlocks()

	srv.TickEntities(rng)
}

func TestServer20Players200Mobs20TPSStress(t *testing.T) {
	fixture := setupVanilla20TPSStressWorld(t)
	srv := fixture.srv

	numTicks := 60
	if testing.Short() {
		numTicks = 20
	}

	// Run concurrent read/movement workers alongside the 20-TPS tick loop to stress -race safety.
	stopWorkers := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		workerIdx := w
		go func() {
			defer wg.Done()
			p := fixture.players[workerIdx]
			for i := 0; ; i++ {
				select {
				case <-stopWorkers:
					return
				default:
				}
				snap := p.Snapshot()
				_ = srv.PlayerCount()
				_, _ = srv.WorldTime()
				_ = srv.Entities().Count()
				// Small bounded jitter within the player's chunk to exercise concurrent movement + tracker reads.
				dx := float64(i%3) * 0.05
				srv.SetPlayerTransform(p, snap.X+dx-0.05, snap.Y, snap.Z, snap.Yaw, snap.Pitch, true)
				time.Sleep(time.Millisecond)
			}
		}()
	}

	rng := rand.New(rand.NewSource(261246))
	durations := make([]time.Duration, 0, numTicks)
	var total time.Duration

	for tick := 0; tick < numTicks; tick++ {
		start := time.Now()
		stepFullVanilla20TPSTick(srv, rng)
		dt := time.Since(start)
		durations = append(durations, dt)
		total += dt
		if tick > 0 && tick%40 == 0 {
			fixture.replenishSteadyState()
		}
	}

	close(stopWorkers)
	wg.Wait()

	sorted := slices.Clone(durations)
	slices.Sort(sorted)
	mean := total / time.Duration(len(sorted))
	p50 := sorted[len(sorted)/2]
	p95Idx := (len(sorted)*95 + 99) / 100
	if p95Idx >= len(sorted) {
		p95Idx = len(sorted) - 1
	}
	p95 := sorted[p95Idx]
	maxDur := sorted[len(sorted)-1]

	t.Logf("20-player / 200-mob full 20-TPS stress (%d ticks, race=%v, packets=%d, entities=%d): mean=%v p50=%v p95=%v max=%v",
		numTicks, isRaceDetectorEnabled(), fixture.packetsSent.Load(), srv.Entities().Count(), mean, p50, p95, maxDur)

	if srv.PlayerCount() != 20 {
		t.Fatalf("PlayerCount after stress = %d, want 20", srv.PlayerCount())
	}
	if fixture.packetsSent.Load() == 0 {
		t.Fatal("expected active 20-player/200-mob tick loop to emit outbound packets")
	}

	// Enforce generous CI-safe 50ms 20-TPS budget under non-race; keep a relaxed sanity bound under -race.
	if !isRaceDetectorEnabled() {
		const maxMean = 50 * time.Millisecond
		const maxP95 = 100 * time.Millisecond
		if mean > maxMean {
			t.Fatalf("mean tick duration %v exceeded 50ms 20-TPS budget", mean)
		}
		if p95 > maxP95 {
			t.Fatalf("p95 tick duration %v exceeded %v CI-safe budget", p95, maxP95)
		}
	} else {
		const raceMaxMean = 500 * time.Millisecond
		if mean > raceMaxMean {
			t.Fatalf("race-enabled mean tick duration %v exceeded %v sanity bound", mean, raceMaxMean)
		}
	}
}

func TestEntityTrackerSyncTamedWolfNoDeadlock(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	var sawEntityData atomic.Bool
	owner, err := srv.RegisterPlayer(Profile{Name: "WolfTracker", UUID: OfflineUUID("WolfTracker")}, func(id int32, _ []byte) error {
		if id == PlaySetEntityDataCB {
			sawEntityData.Store(true)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(owner)
	surfaceY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(owner, 8.5, surfaceY, 8.5, 0, 0, true)

	wolfID, err := srv.SpawnMobInDimension(world.DimensionOverworld, 10.5, surfaceY, 8.5, MobTypeWolf)
	if err != nil {
		t.Fatalf("SpawnMobInDimension(wolf): %v", err)
	}
	if !srv.TameMob(wolfID, owner) {
		t.Fatal("TameMob(wolf) returned false")
	}
	srv.SetMobHealth(wolfID, 32.0)

	// Must complete without self-deadlocking EntityTracker.mu and emit wolf metadata.
	srv.BroadcastEntities()
	srv.TickEntities(rand.New(rand.NewSource(42)))
	if !sawEntityData.Load() {
		t.Fatal("expected viewer to receive PlaySetEntityDataCB when tracking tamed Wolf")
	}
}

func BenchmarkServerFullTick20Players200Mobs(b *testing.B) {
	fixture := setupVanilla20TPSStressWorld(b)
	srv := fixture.srv
	rng := rand.New(rand.NewSource(261246))

	// Warm up one tick before timing.
	stepFullVanilla20TPSTick(srv, rng)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i > 0 && i%100 == 0 {
			b.StopTimer()
			fixture.replenishSteadyState()
			b.StartTimer()
		}
		stepFullVanilla20TPSTick(srv, rng)
	}
}
