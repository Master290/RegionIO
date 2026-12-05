package server

import (
	"math"
	"math/rand"
	"strings"
	"testing"

	"regionio/internal/registry"
	"regionio/internal/world"
)

func TestVanillaExplosionCascadedDropsAndPushUps(t *testing.T) {
	srv := newDispenserTestServer(t)
	dim := world.DimensionOverworld
	cache := srv.BindTNTAndFireMechanics(dim)

	dirt, _ := world.BlockStateByName("minecraft:dirt", nil)
	torch, _ := world.BlockStateByName("minecraft:torch", nil)
	obsidian, _ := world.BlockStateByName("minecraft:obsidian", nil)

	// Build a shielded obsidian column with one dirt block at (20,70,20) and a torch on top at (20,71,20),
	// shielded from the explosion ray at (20,69,20) so dirt breaks directly and torch cascades!
	for x := 17; x <= 23; x++ {
		for z := 17; z <= 23; z++ {
			for y := 67; y <= 74; y++ {
				cache.SetBlock(x, y, z, world.StateAir)
			}
			cache.SetBlock(x, 66, z, world.StateBedrock)
		}
	}
	cache.SetBlock(20, 70, 20, dirt)
	cache.SetBlock(20, 71, 20, torch)
	// Shield the torch itself from direct explosion rays with obsidian on 4 sides at y=71,
	// while exposing the dirt block from below at (20,69,20).
	cache.SetBlock(19, 71, 20, obsidian)
	cache.SetBlock(21, 71, 20, obsidian)
	cache.SetBlock(20, 71, 19, obsidian)
	cache.SetBlock(20, 71, 21, obsidian)

	srv.DetonateExplosion(ExplosionOptions{
		Dimension: dim,
		X:         20.5,
		Y:         69.5,
		Z:         20.5,
		Radius:    2.0,
		Category:  ExplosionSourceTNT,
		Rng:       rand.New(rand.NewSource(17)),
	})

	if cache.GetBlock(20, 70, 20) != world.StateAir {
		t.Fatalf("expected dirt at (20,70,20) to be destroyed")
	}
	if cache.GetBlock(20, 71, 20) != world.StateAir {
		t.Fatalf("expected torch at (20,71,20) to cascade-break when dirt below broke")
	}

	foundTorchDrop := false
	for _, ent := range srv.entities.AppendAll(nil) {
		if ent.IsItem() && ent.Item.ResolvedID() == "minecraft:torch" {
			foundTorchDrop = true
			break
		}
	}
	if !foundTorchDrop {
		t.Fatal("expected cascaded torch broken by explosion to drop minecraft:torch item entity via ApplyBlockUpdateResult")
	}
}

func TestVanillaExplosionMobPipelineKnockbackAndCrystalChain(t *testing.T) {
	srv := newDispenserTestServer(t)
	dim := world.DimensionOverworld
	cache := srv.BindTNTAndFireMechanics(dim)

	for x := 30; x <= 60; x++ {
		for z := 30; z <= 60; z++ {
			cache.SetBlock(x, 64, z, world.StateBedrock)
			for y := 65; y <= 72; y++ {
				cache.SetBlock(x, y, z, world.StateAir)
			}
		}
	}

	activator, _ := addDispenserTestPlayer(t, srv, "BlastOwner")
	srv.SetPlayerTransform(activator, 58.0, 65.0, 58.0, 0, 0, true)

	// 1. Non-lethal blast knocks a surviving mob away with 3D velocity.
	golemID, err := srv.SpawnMob(43.5, 65.0, 40.5, MobTypeZombie)
	if err != nil {
		t.Fatalf("SpawnMob zombie: %v", err)
	}
	srv.SetMobHealth(golemID, 100.0) // ensure survival

	srv.DetonateExplosion(ExplosionOptions{
		Dimension: dim,
		X:         40.5,
		Y:         65.5,
		Z:         40.5,
		Radius:    3.0,
		Category:  ExplosionSourceTNT,
		Activator: activator,
		Rng:       rand.New(rand.NewSource(3)),
	})
	survivor := srv.entities.Get(golemID)
	if survivor == nil {
		t.Fatal("expected high-HP zombie to survive explosion")
	}
	if survivor.VelocityX <= 0 {
		t.Fatalf("expected surviving mob at +X from blast to receive +X knockback velocity, got vx=%d vy=%d vz=%d",
			survivor.VelocityX, survivor.VelocityY, survivor.VelocityZ)
	}
	if srv.MobHealth(golemID) >= 100.0 {
		t.Fatalf("expected surviving mob health to decrease, got %v", srv.MobHealth(golemID))
	}

	// 2. Lethal blast kills a large slime -> triggers Slime splitting, loot/XP pipeline, and entity removal!
	slimeID, err := srv.SpawnMob(41.5, 65.0, 50.5, MobTypeSlime)
	if err != nil {
		t.Fatalf("SpawnMob slime: %v", err)
	}
	srv.SetSlimeSize(slimeID, 4)
	srv.SetMobHealth(slimeID, 4.0)

	srv.DetonateExplosion(ExplosionOptions{
		Dimension: dim,
		X:         40.5,
		Y:         65.5,
		Z:         50.5,
		Radius:    4.0,
		Category:  ExplosionSourceTNT,
		Activator: activator,
		Rng:       rand.New(rand.NewSource(5)),
	})

	if srv.entities.Get(slimeID) != nil {
		t.Fatal("expected lethally exploded slime to be removed from entities (not left alive at 0 HP)")
	}
	childSlimes := 0
	xpOrbs := 0
	for _, ent := range srv.entities.AppendAll(nil) {
		if canonicalResourceName(ent.TypeName) == MobTypeSlime && ent.ID != slimeID {
			childSlimes++
		}
		if ent.IsExperienceOrb() {
			xpOrbs++
		}
	}
	if childSlimes < 2 {
		t.Fatalf("expected lethal explosion on size-4 slime to split into >= 2 smaller slimes, got %d", childSlimes)
	}
	if xpOrbs == 0 {
		t.Fatal("expected lethal player-activated explosion to spawn XP orbs")
	}

	// 3. Exposed End Crystal chain-detonates from TNT explosion; shielded End Crystal survives!
	obsidian, _ := world.BlockStateByName("minecraft:obsidian", nil)
	cache.SetBlock(50, 64, 40, obsidian)
	cache.SetBlock(56, 64, 40, obsidian)
	// Wall between blast (52.5, 65.5, 40.5) and shielded crystal at (56.5, 65, 40.5).
	for dy := 65; dy <= 69; dy++ {
		for dz := 38; dz <= 42; dz++ {
			cache.SetBlock(54, dy, dz, obsidian)
		}
	}
	exposedCrystal, ok1 := srv.PlaceEndCrystalItem(nil, dim, 50, 64, 40)
	shieldedCrystal, ok2 := srv.PlaceEndCrystalItem(nil, dim, 56, 64, 40)
	if !ok1 || !ok2 {
		t.Fatalf("failed to place test End Crystals: ok1=%v ok2=%v", ok1, ok2)
	}

	srv.DetonateExplosion(ExplosionOptions{
		Dimension: dim,
		X:         52.5,
		Y:         65.5,
		Z:         40.5,
		Radius:    4.0,
		Category:  ExplosionSourceTNT,
		Rng:       rand.New(rand.NewSource(9)),
	})

	if _, alive := srv.GetEndCrystalState(exposedCrystal); alive {
		t.Fatal("expected exposed End Crystal within blast radius to chain-detonate")
	}
	if _, alive := srv.GetEndCrystalState(shieldedCrystal); !alive {
		t.Fatal("expected End Crystal shielded behind obsidian wall to survive blast")
	}
}

func TestVanillaExplosionBlockEntityDropsDimensionAware(t *testing.T) {
	srv := newDispenserTestServer(t)
	nether := world.DimensionNether
	nCache := srv.BindTNTAndFireMechanics(nether)

	for x := 8; x <= 22; x++ {
		for z := 8; z <= 22; z++ {
			nCache.SetBlock(x, 64, z, world.StateBedrock)
			for y := 65; y <= 70; y++ {
				nCache.SetBlock(x, y, z, world.StateAir)
			}
		}
	}

	// Place Chest, Brewing Stand, Shulker Box, Lectern, Jukebox, Sign, and Beacon in the NETHER!
	chestSt, _ := world.BlockStateByName("minecraft:chest", nil)
	brewingSt, _ := world.BlockStateByName("minecraft:brewing_stand", nil)
	shulkerSt, _ := world.BlockStateByName("minecraft:red_shulker_box", nil)
	lecternSt, _ := world.BlockStateByName("minecraft:lectern", nil)
	jukeboxSt, _ := world.BlockStateByName("minecraft:jukebox", nil)
	signSt, _ := world.BlockStateByName("minecraft:oak_sign", nil)
	beaconSt, _ := world.BlockStateByName("minecraft:beacon", nil)

	nCache.SetBlock(13, 65, 15, chestSt)
	srv.SetChestSlotInDim(nether, 13, 65, 15, 0, world.NewNamedItemStack("minecraft:diamond", 5))

	nCache.SetBlock(14, 65, 15, brewingSt)
	var brewItems [BrewingStandSlotCount]world.ItemStack
	brewItems[3] = world.NewNamedItemStack("minecraft:nether_wart", 3)
	srv.SetBrewingStandState(BrewingStandBlockEntity{
		Dimension: nether,
		X:         14,
		Y:         65,
		Z:         15,
		Items:     brewItems,
	})

	shulkerData := &ShulkerBoxItemData{CustomName: "NetherPack"}
	shulkerData.Slots[0] = world.NewNamedItemStack("minecraft:emerald", 7)
	srv.PlaceShulkerBoxFromItem(nether, 16, 65, 15, shulkerSt, shulkerData)

	nCache.SetBlock(15, 65, 14, lecternSt)
	srv.SetLecternAt(&LecternBlockEntity{
		Dimension: nether,
		X:         15,
		Y:         65,
		Z:         14,
		Book:      world.NewNamedItemStack("minecraft:writable_book", 1),
	})

	nCache.SetBlock(15, 65, 16, jukeboxSt)
	srv.SetJukeboxAt(&JukeboxBlockEntity{
		Dimension:  nether,
		X:          15,
		Y:          65,
		Z:          16,
		RecordItem: world.NewNamedItemStack("minecraft:music_disc_cat", 1),
	})

	nCache.SetBlock(14, 65, 14, signSt)
	srv.SetSignAt(&SignBlockEntity{Dimension: nether, X: 14, Y: 65, Z: 14})

	nCache.SetBlock(16, 65, 16, beaconSt)
	srv.OnBeaconPlaced(nil, nether, 16, 65, 16, "")

	// Detonate TNT in the Nether at (15.5, 65.5, 15.5) with radius 4.0.
	srv.DetonateExplosion(ExplosionOptions{
		Dimension: nether,
		X:         15.5,
		Y:         65.5,
		Z:         15.5,
		Radius:    4.0,
		Category:  ExplosionSourceTNT,
		Rng:       rand.New(rand.NewSource(11)),
	})

	dropped := make(map[string]int32)
	var shulkerDropID int32
	for _, ent := range srv.entities.AppendAll(nil) {
		if ent.IsItem() && ent.EffectiveDimension() == nether {
			id := ent.Item.ResolvedID()
			dropped[id] += ent.Item.Count
			if id == "minecraft:red_shulker_box" {
				shulkerDropID = ent.ID
			}
		}
	}

	if dropped["minecraft:diamond"] != 5 {
		t.Fatalf("expected Nether chest to drop 5 diamonds in Nether, got %d (all=%v)", dropped["minecraft:diamond"], dropped)
	}
	if dropped["minecraft:nether_wart"] != 3 {
		t.Fatalf("expected Nether brewing stand to drop 3 nether_wart in Nether, got %d (all=%v)", dropped["minecraft:nether_wart"], dropped)
	}
	if dropped["minecraft:writable_book"] != 1 {
		t.Fatalf("expected Nether lectern to drop held writable_book, got %d (all=%v)", dropped["minecraft:writable_book"], dropped)
	}
	if dropped["minecraft:music_disc_cat"] != 1 {
		t.Fatalf("expected Nether jukebox to drop music_disc_cat, got %d (all=%v)", dropped["minecraft:music_disc_cat"], dropped)
	}
	if shulkerDropID <= 0 {
		t.Fatalf("expected red_shulker_box to drop shulker box item, got drops=%v", dropped)
	}
	preserved, ok := srv.DroppedShulkerBoxItemData(shulkerDropID)
	if !ok || preserved == nil || preserved.Slots[0].ResolvedID() != "minecraft:emerald" || preserved.Slots[0].Count != 7 {
		t.Fatalf("expected exploded shulker box item to preserve 7 emeralds, got ok=%v data=%+v", ok, preserved)
	}
	if _, exists := srv.GetSignAt(nether, 14, 65, 14); exists {
		t.Fatal("expected exploded sign block entity to be cleaned up")
	}
	if _, exists := srv.BeaconAtInDim(nether, 16, 65, 16); exists {
		t.Fatal("expected exploded beacon block entity to be cleaned up")
	}
}

func TestVanillaEndCrystalExplosionSourceAndRespawnCeremony(t *testing.T) {
	srv := newTestMapServer(t)
	srv.SetDifficulty(DifficultyNormal)
	dim := world.DimensionEnd
	endCache := srv.DimensionChunks(dim)

	obsidian, _ := world.BlockStateByName("minecraft:obsidian", nil)
	cobble, _ := world.BlockStateByName("minecraft:cobblestone", nil)

	for x := 15; x <= 25; x++ {
		for z := 15; z <= 25; z++ {
			endCache.SetBlock(x, 64, z, obsidian)
			for y := 65; y <= 70; y++ {
				endCache.SetBlock(x, y, z, world.StateAir)
			}
		}
	}
	endCache.SetBlock(22, 65, 20, cobble)

	// 1. Even with mobGriefing=false, DestroyEndCrystal MUST break blocks (ExplosionSourceBlock, not Mob/Wither)!
	srv.SetMobGriefing(false)
	var chatMessages []string
	victim, err := srv.RegisterPlayer(Profile{Name: "CrystalVictim", UUID: OfflineUUID("CrystalVictim")}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerDimension(victim, dim)
	srv.SetPlayerGameMode(victim, GameModeSurvival)
	srv.SetPlayerHealth(victim, 2.0, 20, 5.0)
	srv.SetPlayerTransform(victim, 21.5, 65.0, 20.5, 0, 0, true)

	// Capture death messages via a watcher session.
	_, _ = srv.RegisterPlayer(Profile{Name: "DeathWatcher", UUID: OfflineUUID("DeathWatcher")}, func(id int32, body []byte) error {
		if len(body) > 0 && strings.Contains(string(body), "CrystalVictim") {
			chatMessages = append(chatMessages, string(body))
		}
		return nil
	})

	cid, placed := srv.PlaceEndCrystalItem(nil, dim, 20, 64, 20)
	if !placed || cid <= 0 {
		t.Fatal("failed to place End Crystal")
	}
	if !srv.DestroyEndCrystal(cid, nil) {
		t.Fatal("DestroyEndCrystal returned false")
	}

	if endCache.GetBlock(22, 65, 20) != world.StateAir {
		t.Fatalf("expected DestroyEndCrystal to destroy cobblestone even when mobGriefing=false, got %s", world.BlockName(endCache.GetBlock(22, 65, 20)))
	}
	if !victim.IsDead() {
		t.Fatal("expected nearby 2-HP player to die from End Crystal blast")
	}
	for _, msg := range chatMessages {
		if strings.Contains(strings.ToLower(msg), "wither") {
			t.Fatalf("End Crystal death message must not mention Wither, got %q", msg)
		}
	}

	// 2. Placing 4 crystals on the Exit Portal rim triggers staged 100-tick StartEnderDragonRespawnSequence!
	srv.SetMobGriefing(true)
	dragonID, err := srv.StartEndDragonFight()
	if err != nil || dragonID <= 0 {
		t.Fatalf("StartEndDragonFight: id=%d err=%v", dragonID, err)
	}
	_, killed := srv.DamageEnderDragon(dragonID, 500.0, nil, false)
	if !killed {
		t.Fatal("expected dragon kill")
	}
	portalY := srv.GetEnderDragonFightState().PortalY
	endCache.SetBlock(0, portalY+4, 0, world.StateAir)

	for i, off := range [4][2]int{{0, -3}, {0, 3}, {-3, 0}, {3, 0}} {
		if _, ok := srv.PlaceEndCrystalItem(nil, dim, off[0], portalY, off[1]); !ok {
			t.Fatalf("PlaceEndCrystalItem #%d failed", i)
		}
	}
	st := srv.GetEnderDragonFightState()
	if !st.Respawning || st.DragonAlive {
		t.Fatalf("expected 4th rim crystal to start Respawning ceremony (not instant spawn), got %+v", st)
	}
	rng := rand.New(rand.NewSource(42))
	for tick := 0; tick < EnderDragonRespawnDurationTicks; tick++ {
		srv.TickEnderDragons(rng)
	}
	after := srv.GetEnderDragonFightState()
	if after.Respawning || !after.DragonAlive || after.DragonEntityID <= 0 {
		t.Fatalf("expected dragon alive after 100-tick respawn ceremony, got %+v", after)
	}
}

func TestVanillaMultiDimensionRandomTicksAndTurtleEggHatching(t *testing.T) {
	srv := newDispenserTestServer(t)

	// 1. SetRandomTickSpeed must update Overworld, Nether, and End caches!
	srv.SetRandomTickSpeed(42)
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		if got := srv.DimensionChunks(dim).RandomTickSpeed(); got != 42 {
			t.Fatalf("DimensionChunks(%s).RandomTickSpeed() = %d, want 42", dim, got)
		}
	}

	// 2. TickRandomBlocks ticks Nether wart in Nether!
	nCache := srv.DimensionChunks(world.DimensionNether)
	soulSand, _ := world.BlockStateByName("minecraft:soul_sand", nil)
	wart0, _ := world.BlockStateIDByProperties("minecraft:nether_wart", map[string]string{"age": "0"})
	for dx := 0; dx < 4; dx++ {
		for dz := 0; dz < 4; dz++ {
			nCache.SetBlock(10+dx, 64, 10+dz, soulSand)
			nCache.SetBlock(10+dx, 65, 10+dz, wart0)
		}
	}

	srv.SetDoFireTick(false)
	srv.SetRandomTickSpeed(400)
	grew := false
	for i := 0; i < 120 && !grew; i++ {
		srv.TickRandomBlocks()
		for dx := 0; dx < 4 && !grew; dx++ {
			for dz := 0; dz < 4; dz++ {
				if nCache.GetBlock(10+dx, 65, 10+dz) != wart0 {
					grew = true
					break
				}
			}
		}
	}
	if !grew {
		t.Fatal("expected TickRandomBlocks to grow nether_wart in minecraft:the_nether")
	}

	// 3. Turtle egg hatching during TickRandomBlocks at pre-dawn dayTime spawns baby turtles!
	owCache := srv.DimensionChunks(world.DimensionOverworld)
	sand, _ := world.BlockStateByName("minecraft:sand", nil)
	eggHatch2 := world.TurtleEggState(2, 2)
	owCache.SetBlock(18, 64, 18, sand)
	owCache.SetBlock(18, 65, 18, eggHatch2)
	srv.SetWorldTime(100, 21700)

	for i := 0; i < 80 && owCache.GetBlock(18, 65, 18) != world.StateAir; i++ {
		srv.TickRandomBlocks()
	}
	if owCache.GetBlock(18, 65, 18) != world.StateAir {
		t.Fatalf("expected turtle_egg[eggs=2,hatch=2] to hatch during TickRandomBlocks at dayTime=21700")
	}
	babyTurtles := 0
	for _, ent := range srv.entities.AppendAll(nil) {
		if canonicalResourceName(ent.TypeName) == "minecraft:turtle" &&
			math.Abs(ent.X-18.5) < 2.0 && math.Abs(ent.Z-18.5) < 2.0 {
			if !srv.IsMobBaby(ent.ID) {
				t.Fatalf("expected hatched turtle %d to be a baby mob", ent.ID)
			}
			babyTurtles++
		}
	}
	if babyTurtles != 2 {
		t.Fatalf("expected 2 baby turtles spawned from hatched egg block, got %d", babyTurtles)
	}
}

func TestVanillaWeatherSyncPrecipitationAndDaylightDetectors(t *testing.T) {
	srv := newSurvivalTestServer(t)
	owCache := srv.DimensionChunks(world.DimensionOverworld)
	owCache.SetDimensionType(world.OverworldDimensionType)

	// 1. SetWeather syncs raining state to Overworld cache so rain extinguishes fire & hydrates farmland.
	srv.SetWeather(WeatherRain, 200)
	if !owCache.IsRaining() {
		t.Fatal("expected SetWeather(WeatherRain) to sync cache.IsRaining() = true")
	}
	srv.SetWeather(WeatherClear, 200)
	if owCache.IsRaining() {
		t.Fatal("expected SetWeather(WeatherClear) to sync cache.IsRaining() = false")
	}

	// 2. TickWeather while raining accumulates snow in snowy_plains and fills exposed cauldron in plains.
	snowyPlains := uint16(registry.Index("minecraft:worldgen/biome", "minecraft:snowy_plains"))
	plains := uint16(registry.Index("minecraft:worldgen/biome", "minecraft:plains"))
	stone, _ := world.BlockStateByName("minecraft:stone", nil)
	cauldronSt, _ := world.BlockStateByName("minecraft:cauldron", nil)

	// Chunk (0, 0): snowy_plains flat stone surface at y=64 -> snow accumulates at y=65.
	for x := 0; x < 16; x++ {
		for z := 0; z < 16; z++ {
			owCache.SetBlock(x, 64, z, stone)
			for y := 65; y <= 75; y++ {
				owCache.SetBlock(x, y, z, world.StateAir)
			}
			owCache.SetBiomeAt(x, 65, z, snowyPlains)
		}
	}
	// Chunk (1, 0): plains with exposed cauldrons across the surface so precipitation hits quickly.
	for x := 16; x < 32; x++ {
		for z := 0; z < 16; z++ {
			owCache.SetBlock(x, 64, z, cauldronSt)
			for y := 65; y <= 75; y++ {
				owCache.SetBlock(x, y, z, world.StateAir)
			}
			owCache.SetBiomeAt(x, 65, z, plains)
		}
	}

	srv.SetWeather(WeatherRain, 5000)
	rng := rand.New(rand.NewSource(99))
	sawSnow := false
	sawWaterCauldron := false
	for tick := 0; tick < 600 && (!sawSnow || !sawWaterCauldron); tick++ {
		srv.TickWeather(rng)
		if !sawSnow {
			for x := 0; x < 16 && !sawSnow; x++ {
				for z := 0; z < 16; z++ {
					if world.BlockName(owCache.GetBlock(x, 65, z)) == "minecraft:snow" {
						sawSnow = true
						break
					}
				}
			}
		}
		if !sawWaterCauldron {
			for x := 16; x < 32 && !sawWaterCauldron; x++ {
				for z := 0; z < 16; z++ {
					if world.BlockName(owCache.GetBlock(x, 64, z)) == "minecraft:water_cauldron" {
						sawWaterCauldron = true
						break
					}
				}
			}
		}
	}
	if !sawSnow {
		t.Fatal("expected TickWeather while raining to accumulate snow in snowy_plains")
	}
	if !sawWaterCauldron {
		t.Fatal("expected TickWeather while raining to fill exposed cauldron in plains")
	}

	// 3. advanceWorldTime syncs dayTime & isNight to Overworld cache and refreshes loaded daylight detectors every 20 ticks.
	srv.SetWeather(WeatherClear, 5000)
	detSt, _ := world.BlockStateIDByProperties("minecraft:daylight_detector", map[string]string{
		"inverted": "false",
		"power":    "0",
	})
	owCache.SetBlock(40, 70, 40, detSt)
	for y := 71; y <= 85; y++ {
		owCache.SetBlock(40, y, 40, world.StateAir)
	}

	srv.SetWorldTime(1, 5981) // not on 20-tick boundary yet, but SetWorldTime updates immediately
	if owCache.DayTime() != 5981 || owCache.DayTimeIsNight() {
		t.Fatalf("SetWorldTime did not sync Overworld cache: dayTime=%d isNight=%v", owCache.DayTime(), owCache.DayTimeIsNight())
	}
	if got := world.BlockProperties(owCache.GetBlock(40, 70, 40))["power"]; got != "15" {
		t.Fatalf("expected daylight detector power=15 at noon after SetWorldTime, got %s", got)
	}

	// Move to night just before a 20-tick boundary without calling SetWorldTime, then step advanceWorldTime to tick 20.
	srv.clock.gameTime.Store(19)
	srv.clock.dayTime.Store(17999)
	srv.advanceWorldTime() // gameTime=20, dayTime=18000 (midnight!)
	if owCache.DayTime() != 18000 || !owCache.DayTimeIsNight() {
		t.Fatalf("advanceWorldTime did not sync midnight to cache: dayTime=%d isNight=%v", owCache.DayTime(), owCache.DayTimeIsNight())
	}
	if got := world.BlockProperties(owCache.GetBlock(40, 70, 40))["power"]; got != "0" {
		t.Fatalf("expected periodic 20-tick daylight detector sync to drop power to 0 at midnight, got %s", got)
	}
}
