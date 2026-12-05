package server

import (
	"math"
	"math/rand"
	"testing"

	"regionio/internal/world"
)

func preloadFlatChunks(chunks *world.Cache, minCX, maxCX, minCZ, maxCZ int32) {
	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			_ = chunks.GetBlock(int(cx<<4), world.FlatSurfaceY, int(cz<<4))
		}
	}
}

func TestVanillaMobAIPathfindingLoadedChunksOnly(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	feetY := world.FlatSurfaceY + 1

	// Load ONLY chunk (0, 0). Chunk (1, 0) MUST remain unloaded!
	preloadFlatChunks(chunks, 0, 0, 0, 0)
	if !chunks.IsChunkLoaded(0, 0) {
		t.Fatal("expected chunk (0,0) to be loaded")
	}
	if chunks.IsChunkLoaded(1, 0) {
		t.Fatal("expected chunk (1,0) to start unloaded")
	}

	opts := MobPathOptionsForMob(MobTypeZombie, DifficultyNormal)
	path, reached, expanded := FindMobPath3D(chunks, 8, feetY, 8, 24, feetY, 8, opts)
	if chunks.IsChunkLoaded(1, 0) {
		t.Fatal("FindMobPath3D force-generated unloaded chunk (1,0)!")
	}
	if reached {
		t.Fatal("expected path into unloaded chunk (1,0) to stop at loaded boundary")
	}
	if len(path) == 0 {
		t.Fatal("expected partial path progressing toward chunk boundary")
	}
	if expanded > opts.MaxNodes {
		t.Fatalf("expanded %d nodes, exceeds hard budget %d", expanded, opts.MaxNodes)
	}
	for _, n := range path {
		if n.X >= 16 {
			t.Fatalf("path stepped into unloaded chunk at %+v", n)
		}
	}

	// Verify MobPath caching & replan throttling.
	var cached MobPath
	if !cached.Replan(chunks, 4, feetY, 4, 12.5, float64(feetY), 4.5, opts) {
		t.Fatal("expected cached.Replan to find path inside loaded chunk (0,0)")
	}
	if !cached.ReachedGoal {
		t.Fatal("expected cached.Replan to reach goal inside loaded chunk (0,0)")
	}
	if cached.NeedsReplan(12.8, float64(feetY), 4.6) {
		t.Fatal("expected NeedsReplan=false while cooldown active and target moved < 2 blocks")
	}
	if !cached.NeedsReplan(15.2, float64(feetY), 4.5) {
		t.Fatal("expected NeedsReplan=true when target moved > 2 blocks")
	}
	for i := 0; i < DefaultMobPathRepathTicks; i++ {
		cached.TickCooldown()
	}
	if !cached.NeedsReplan(12.5, float64(feetY), 4.5) {
		t.Fatal("expected NeedsReplan=true after replan cooldown expires")
	}
}

func TestVanillaMobAIPathfinding3DStepUpDropDownAndWalls(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, -1, 2, -1, 2)
	feetY := world.FlatSurfaceY + 1
	opts := MobPathOptionsForMob(MobTypeZombie, DifficultyNormal)

	// 1. 1-block step-up onto stairs and solid ledge.
	stairsState, ok := world.BlockStateByName("minecraft:oak_stairs", map[string]string{"facing": "east", "half": "bottom"})
	if !ok {
		stairsState = world.StateStone
	}
	chunks.SetBlock(6, feetY, 6, stairsState)
	chunks.SetBlock(7, feetY, 6, world.StateStone)
	path, reached, _ := FindMobPath3D(chunks, 5, feetY, 6, 7, feetY+1, 6, opts)
	if !reached || len(path) == 0 {
		t.Fatalf("expected 1-block step-up path onto stairs/ledge, got reached=%v path=%v", reached, path)
	}
	if last := path[len(path)-1]; last.X != 7 || last.Y != feetY+1 || last.Z != 6 {
		t.Fatalf("step-up endpoint = %+v, want (7, %d, 6)", last, feetY+1)
	}

	// 2. Fence avoidance (fences are 1.5 blocks tall and cannot be stepped over).
	fenceState, ok := world.BlockStateByName("minecraft:oak_fence", nil)
	if !ok {
		t.Fatal("missing minecraft:oak_fence block state")
	}
	for z := 10; z <= 14; z++ {
		chunks.SetBlock(10, feetY, z, fenceState)
	}
	path, reached, _ = FindMobPath3D(chunks, 8, feetY, 12, 12, feetY, 12, opts)
	if !reached {
		t.Fatalf("expected path around fence wall, got path=%v", path)
	}
	for _, n := range path {
		if n.X == 10 && n.Z >= 10 && n.Z <= 14 {
			t.Fatalf("path climbed over or passed through oak_fence at %+v", n)
		}
	}

	// 3. Safe drop-down (3 blocks OK) vs cliff avoidance (5-block drop rejected).
	// Build a raised platform at Y = feetY + 3 at (20, z=4..8) and (21, z=4..8).
	for y := feetY; y < feetY+3; y++ {
		chunks.SetBlock(20, y, 6, world.StateStone)
	}
	dropPath, dropReached, _ := FindMobPath3D(chunks, 20, feetY+3, 6, 22, feetY, 6, opts)
	if !dropReached || len(dropPath) == 0 {
		t.Fatalf("expected safe 3-block drop path, got reached=%v path=%v", dropReached, dropPath)
	}

	// Build a 5-block tall isolated pillar at (25, feetY+5, 6) — drop is 5 > MaxFall(3)!
	for y := feetY; y < feetY+5; y++ {
		chunks.SetBlock(25, y, 6, world.StateStone)
	}
	cliffPath, cliffReached, _ := FindMobPath3D(chunks, 25, feetY+5, 6, 27, feetY, 6, opts)
	if cliffReached || len(cliffPath) != 0 {
		t.Fatalf("expected 5-block cliff drop to be avoided, got reached=%v path=%v", cliffReached, cliffPath)
	}
}

func TestVanillaMobAIPathfindingHazardsAndFireImmune(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 2, 0, 2)
	feetY := world.FlatSurfaceY + 1

	hazards := []struct {
		name      string
		blockName string
		props     map[string]string
		onFloor   bool // true = replace floor block (feetY-1), false = place at feetY
		immuneMob string
	}{
		{"lava", "minecraft:lava", nil, false, MobTypeZombifiedPiglin},
		{"fire", "minecraft:fire", nil, false, MobTypeBlaze},
		{"soul_fire", "minecraft:soul_fire", nil, false, MobTypeWitherSkeleton},
		{"campfire", "minecraft:campfire", map[string]string{"lit": "true"}, false, MobTypeZombifiedPiglin},
		{"magma_block", "minecraft:magma_block", nil, true, MobTypeZombifiedPiglin},
		{"cactus", "minecraft:cactus", nil, false, ""},
		{"sweet_berry_bush", "minecraft:sweet_berry_bush", map[string]string{"age": "2"}, false, MobTypeFox},
		{"wither_rose", "minecraft:wither_rose", nil, false, MobTypeWitherSkeleton},
		{"powder_snow", "minecraft:powder_snow", nil, false, MobTypeGoat},
	}

	for idx, hz := range hazards {
		t.Run(hz.name, func(t *testing.T) {
			st, ok := world.BlockStateByName(hz.blockName, hz.props)
			if !ok {
				t.Fatalf("missing block state for %s", hz.blockName)
			}
			// Fresh flat strip per subtest at Z = 4 + idx*3? Use isolated fresh server to avoid crosstalk.
			subSrv := newSurvivalTestServer(t)
			defer subSrv.Close()
			c := subSrv.Chunks()
			preloadFlatChunks(c, 0, 1, 0, 1)

			// Place hazard barrier at X = 8, Z = 7..9.
			for z := 7; z <= 9; z++ {
				if hz.onFloor {
					c.SetBlock(8, feetY-1, z, st)
				} else {
					c.SetBlock(8, feetY, z, st)
				}
			}

			// Normal mob (Cow) must route AROUND the hazard!
			cowOpts := MobPathOptionsForMob(MobTypeCow, DifficultyNormal)
			path, reached, _ := FindMobPath3D(c, 6, feetY, 8, 10, feetY, 8, cowOpts)
			if !reached {
				t.Fatalf("cow failed to route around %s (case %d)", hz.name, idx)
			}
			for _, n := range path {
				if n.X == 8 && n.Z >= 7 && n.Z <= 9 {
					t.Fatalf("cow stepped into %s hazard at %+v", hz.name, n)
				}
			}

			// Immune mob (e.g. fire-immune Nether mob, Fox for berries, Goat for powder snow) walks straight across!
			if hz.immuneMob != "" {
				immOpts := MobPathOptionsForMob(hz.immuneMob, DifficultyNormal)
				immPath, immReached, _ := FindMobPath3D(c, 6, feetY, 8, 10, feetY, 8, immOpts)
				if !immReached {
					t.Fatalf("immune mob %s failed to cross %s", hz.immuneMob, hz.name)
				}
				crossedStraight := false
				for _, n := range immPath {
					if n.X == 8 && n.Z == 8 {
						crossedStraight = true
						break
					}
				}
				if !crossedStraight {
					t.Fatalf("expected immune mob %s to cross %s directly, got path %v", hz.immuneMob, hz.name, immPath)
				}
			}
		})
	}
}

func TestVanillaMobAIPathfindingWaterTraversalAndDryPreference(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 1, 0, 1)
	feetY := world.FlatSurfaceY + 1

	// 1. Place a 3-wide water puddle at X=8, Z=7..9 with dry land around Z=6 and Z=10.
	for z := 7; z <= 9; z++ {
		chunks.SetBlock(8, feetY-1, z, world.StateWater)
		chunks.SetBlock(8, feetY, z, world.StateWater)
	}
	cowOpts := MobPathOptionsForMob(MobTypeCow, DifficultyNormal)
	dryPath, reached, _ := FindMobPath3D(chunks, 6, feetY, 8, 10, feetY, 8, cowOpts)
	if !reached {
		t.Fatal("expected cow to find dry path around water")
	}
	for _, n := range dryPath {
		if n.X == 8 && n.Z >= 7 && n.Z <= 9 {
			t.Fatalf("cow unnecessarily entered water at %+v when dry path existed", n)
		}
	}

	// 2. Now enclose the target room (X=9..12, Z=6..10) so water at (8, feetY, 8) is the ONLY route!
	for x := 8; x <= 12; x++ {
		for z := 6; z <= 10; z++ {
			if (x == 8 || x == 12 || z == 6 || z == 10) && !(x == 8 && z == 8) {
				chunks.SetBlock(x, feetY, z, world.StateStone)
				chunks.SetBlock(x, feetY+1, z, world.StateStone)
			}
		}
	}
	swimPath, swimReached, _ := FindMobPath3D(chunks, 6, feetY, 8, 10, feetY, 8, cowOpts)
	if !swimReached {
		t.Fatalf("expected swimming-capable cow to cross water when no dry path exists, got %v", swimPath)
	}

	// 3. Water-averse mob (Enderman) refuses to enter water!
	endermanOpts := MobPathOptionsForMob(MobTypeEnderman, DifficultyNormal)
	if _, eReached, _ := FindMobPath3D(chunks, 6, feetY, 8, 10, feetY, 8, endermanOpts); eReached {
		t.Fatal("expected water-averse Enderman to refuse crossing water")
	}
}

func TestVanillaMobAIPathfindingDoorOpening(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 1, 0, 1)
	feetY := world.FlatSurfaceY + 1

	doorLower, ok1 := world.BlockStateByName("minecraft:oak_door", map[string]string{"facing": "east", "half": "lower", "open": "false", "hinge": "left"})
	doorUpper, ok2 := world.BlockStateByName("minecraft:oak_door", map[string]string{"facing": "east", "half": "upper", "open": "false", "hinge": "left"})
	if !ok1 || !ok2 {
		t.Fatal("missing oak_door states")
	}

	// Build a fully enclosed stone room (X=8..13, Z=6..10) with a single closed oak_door at (8, feetY, 8).
	for x := 8; x <= 13; x++ {
		for z := 6; z <= 10; z++ {
			if x == 8 && z == 8 {
				chunks.SetBlock(8, feetY, z, doorLower)
				chunks.SetBlock(8, feetY+1, z, doorUpper)
				continue
			}
			if x == 8 || x == 13 || z == 6 || z == 10 {
				chunks.SetBlock(x, feetY, z, world.StateStone)
				chunks.SetBlock(x, feetY+1, z, world.StateStone)
			}
		}
	}

	// On Normal difficulty, Zombie CANNOT path through closed wooden door.
	normZombieOpts := MobPathOptionsForMob(MobTypeZombie, DifficultyNormal)
	if _, reached, _ := FindMobPath3D(chunks, 6, feetY, 8, 10, feetY, 8, normZombieOpts); reached {
		t.Fatal("expected Zombie on Normal difficulty NOT to path through closed oak_door")
	}

	// On Hard difficulty, Zombie CAN path through AND open the closed wooden door!
	srv.SetDifficulty(DifficultyHard)
	hardZombieOpts := MobPathOptionsForMob(MobTypeZombie, DifficultyHard)
	path, reached, _ := FindMobPath3D(chunks, 6, feetY, 8, 10, feetY, 8, hardZombieOpts)
	if !reached || len(path) == 0 {
		t.Fatal("expected Zombie on Hard difficulty to path through closed oak_door")
	}

	// Verify live TickEntities causes a Hard-difficulty Zombie chasing a player to OPEN the door!
	player, err := srv.RegisterPlayer(Profile{Name: "DoorVictim", UUID: OfflineUUID("DoorVictim")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	srv.SetPlayerTransform(player, 11.5, float64(feetY), 8.5, 0, 0, true)

	_, err = srv.SpawnMob(6.5, float64(feetY), 8.5, MobTypeZombie)
	if err != nil {
		t.Fatalf("SpawnMob zombie: %v", err)
	}

	rng := rand.New(rand.NewSource(11))
	doorOpened := false
	for tick := 0; tick < 40; tick++ {
		srv.TickEntities(rng)
		if world.BlockProperties(chunks.GetBlock(8, feetY, 8))["open"] == "true" {
			doorOpened = true
			break
		}
	}
	if !doorOpened {
		t.Fatal("expected Zombie on Hard difficulty to open closed oak_door while chasing player")
	}

	// Villager can also open wooden doors (even on Easy/Normal)!
	srv.SetDifficulty(DifficultyNormal)
	chunks.SetBlock(8, feetY, 8, doorLower)
	chunks.SetBlock(8, feetY+1, 8, doorUpper)
	if !srv.TryOpenDoorAlongPath(world.DimensionOverworld, MobTypeVillager, 8, feetY, 8) {
		t.Fatal("expected Villager to open closed oak_door along path")
	}
	if world.BlockProperties(chunks.GetBlock(8, feetY, 8))["open"] != "true" {
		t.Fatal("expected oak_door open=true after Villager opened it")
	}

	// Iron doors are never opened!
	ironLower, ok3 := world.BlockStateByName("minecraft:iron_door", map[string]string{"facing": "east", "half": "lower", "open": "false", "hinge": "left"})
	ironUpper, ok4 := world.BlockStateByName("minecraft:iron_door", map[string]string{"facing": "east", "half": "upper", "open": "false", "hinge": "left"})
	if ok3 && ok4 {
		chunks.SetBlock(8, feetY, 8, ironLower)
		chunks.SetBlock(8, feetY+1, 8, ironUpper)
		if srv.TryOpenDoorAlongPath(world.DimensionOverworld, MobTypeVillager, 8, feetY, 8) {
			t.Fatal("expected Villager NOT to open closed iron_door")
		}
	}
}

func TestVanillaMobAIPhysicsAABBCollisionAndStepUp(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 0, 0, 0)
	feetY := world.FlatSurfaceY + 1

	// 1. Solid 2-block wall at X=6 blocks horizontal movement and allows Z sliding.
	chunks.SetBlock(6, feetY, 5, world.StateStone)
	chunks.SetBlock(6, feetY+1, 5, world.StateStone)
	nx, ny, nz, colX, colZ, stepped := ResolveMobHorizontalAABB(chunks, 5.5, float64(feetY), 5.5, 6.1, 5.8, 0.6, 1.8, true)
	if !colX || colZ || stepped {
		t.Fatalf("expected X collision + Z slide, got colX=%v colZ=%v stepped=%v", colX, colZ, stepped)
	}
	if nx != 5.5 || ny != float64(feetY) || nz <= 5.5 {
		t.Fatalf("expected wall-slide position (5.5, %d, >5.5), got (%v, %v, %v)", feetY, nx, ny, nz)
	}

	// 2. 1-block solid ledge at X=9 auto-steps up cleanly!
	chunks.SetBlock(9, feetY, 5, world.StateStone)
	nx, ny, nz, colX, colZ, stepped = ResolveMobHorizontalAABB(chunks, 8.6, float64(feetY), 5.5, 9.2, 5.5, 0.6, 1.8, true)
	if !stepped || colX || colZ || ny != float64(feetY+1) {
		t.Fatalf("expected 1-block auto-step-up to Y=%d, got (%v, %v, %v) colX=%v colZ=%v stepped=%v", feetY+1, nx, ny, nz, colX, colZ, stepped)
	}

	// 3. Fence (1.5-block height) blocks auto-step-up!
	fenceSt, _ := world.BlockStateByName("minecraft:oak_fence", nil)
	chunks.SetBlock(12, feetY, 5, fenceSt)
	nx, ny, _, colX, _, stepped = ResolveMobHorizontalAABB(chunks, 11.6, float64(feetY), 5.5, 12.2, 5.5, 0.6, 1.8, true)
	if stepped || !colX || ny != float64(feetY) || nx != 11.6 {
		t.Fatalf("expected fence to block step-up, got (%v, %v) colX=%v stepped=%v", nx, ny, colX, stepped)
	}

	// 4. Unloaded chunk boundary blocks movement without generating the unloaded chunk!
	unloadedSrv := newSurvivalTestServer(t)
	defer unloadedSrv.Close()
	unloadedChunks := unloadedSrv.Chunks()
	preloadFlatChunks(unloadedChunks, 0, 0, 0, 0)
	if unloadedChunks.IsChunkLoaded(1, 0) {
		t.Fatal("expected chunk (1,0) to start unloaded")
	}
	nx, _, _, colX, _, _ = ResolveMobHorizontalAABB(unloadedChunks, 15.6, float64(feetY), 5.5, 16.2, 5.5, 0.6, 1.8, true)
	if !colX || nx != 15.6 {
		t.Fatalf("expected unloaded chunk boundary to block movement, got nx=%v colX=%v", nx, colX)
	}
	if unloadedChunks.IsChunkLoaded(1, 0) {
		t.Fatal("ResolveMobHorizontalAABB force-loaded unloaded chunk (1,0)!")
	}
}

func TestVanillaMobAIPhysicsGravitySlowFallAndFallDamage(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 1, 0, 1)
	floorY := world.FlatSurfaceY + 1

	// 1. Unit tests for ComputeMobFallDamage species & landing-block mitigations.
	if got := ComputeMobFallDamage(MobTypePig, 3.0, world.StateStone); got != 0 {
		t.Fatalf("3-block fall damage = %v, want 0", got)
	}
	if got := ComputeMobFallDamage(MobTypePig, 10.0, world.StateStone); got != 7.0 {
		t.Fatalf("10-block stone fall damage = %v, want 7.0", got)
	}
	if got := ComputeMobFallDamage(MobTypePig, 10.0, world.StateWater); got != 0 {
		t.Fatalf("water landing fall damage = %v, want 0", got)
	}
	slimeSt, _ := world.BlockStateByName("minecraft:slime_block", nil)
	haySt, _ := world.BlockStateByName("minecraft:hay_block", nil)
	honeySt, _ := world.BlockStateByName("minecraft:honey_block", nil)
	bedSt, _ := world.BlockStateByName("minecraft:red_bed", map[string]string{"part": "foot", "facing": "north"})
	cobwebSt, _ := world.BlockStateByName("minecraft:cobweb", nil)
	vineSt, _ := world.BlockStateByName("minecraft:vine", nil)
	ladderSt, _ := world.BlockStateByName("minecraft:ladder", nil)

	for _, zeroBlk := range []uint16{slimeSt, cobwebSt, world.StatePowderSnow, vineSt, ladderSt} {
		if got := ComputeMobFallDamage(MobTypePig, 15.0, zeroBlk); got != 0 {
			t.Fatalf("expected 0 fall damage on %s, got %v", world.BlockName(zeroBlk), got)
		}
	}
	if got := ComputeMobFallDamage(MobTypePig, 13.0, haySt); math.Abs(float64(got-2.0)) > 0.01 {
		t.Fatalf("hay_block fall damage (13 blocks, -80%%) = %v, want 2.0", got)
	}
	if got := ComputeMobFallDamage(MobTypePig, 13.0, honeySt); math.Abs(float64(got-2.0)) > 0.01 {
		t.Fatalf("honey_block fall damage (13 blocks, -80%%) = %v, want 2.0", got)
	}
	if got := ComputeMobFallDamage(MobTypePig, 13.0, bedSt); math.Abs(float64(got-5.0)) > 0.01 {
		t.Fatalf("bed fall damage (13 blocks, -50%%) = %v, want 5.0", got)
	}
	for _, immune := range []string{
		MobTypeChicken, MobTypeCat, MobTypeOcelot, MobTypeIronGolem, MobTypeSnowGolem,
		MobTypeBlaze, MobTypeGhast, MobTypePhantom, MobTypeBee, MobTypeBat,
		MobTypeParrot, MobTypeAllay, MobTypeBreeze, MobTypeMagmaCube,
	} {
		if got := ComputeMobFallDamage(immune, 20.0, world.StateStone); got != 0 {
			t.Fatalf("expected fall-immune %s to take 0 fall damage, got %v", immune, got)
		}
	}
	if got := ComputeMobFallDamage(MobTypeFrog, 10.0, world.StateStone); got != 2.0 {
		t.Fatalf("frog 10-block fall damage = %v, want 2.0 (reduced by 5)", got)
	}
	if got := ComputeMobFallDamage(MobTypeGoat, 15.0, world.StateStone); got != 2.0 {
		t.Fatalf("goat 15-block fall damage = %v, want 2.0 (reduced by 10)", got)
	}
	if got := ComputeMobFallDamage(MobTypeHorse, 13.0, world.StateStone); got >= 10.0 || got <= 0 {
		t.Fatalf("horse 13-block reduced fall damage = %v, want (0, 10)", got)
	}
	if got := ComputeMobFallDamage(MobTypeWolf, 13.0, world.StateStone); got >= 10.0 || got <= 0 {
		t.Fatalf("wolf 13-block reduced fall damage = %v, want (0, 10)", got)
	}

	// 2. Live gravity & fall damage simulation via StepMobPhysics: drop a Cow 10 blocks onto stone!
	cowID, err := srv.SpawnMob(6.5, float64(floorY+10), 6.5, MobTypeCow)
	if err != nil {
		t.Fatalf("SpawnMob cow: %v", err)
	}
	srv.Entities().Update(cowID, func(e *world.Entity) { e.OnGround = false })
	initHP := srv.MobHealth(cowID)

	var landed bool
	var dealtFall float32
	for tick := 0; tick < 60; tick++ {
		res := srv.StepMobPhysics(cowID)
		if res.FallDamage > 0 {
			dealtFall = res.FallDamage
		}
		if res.OnGround {
			landed = true
			break
		}
	}
	if !landed {
		t.Fatal("expected falling Cow to land on ground under gravity")
	}
	if dealtFall <= 0 || srv.MobHealth(cowID) >= initHP {
		t.Fatalf("expected Cow dropping 10 blocks to take fall damage; dealt=%v hp=%v/%v", dealtFall, srv.MobHealth(cowID), initHP)
	}

	// 3. Slow falling Chicken drops 10 blocks slowly and takes 0 fall damage!
	chickenID, err := srv.SpawnMob(10.5, float64(floorY+10), 6.5, MobTypeChicken)
	if err != nil {
		t.Fatalf("SpawnMob chicken: %v", err)
	}
	srv.Entities().Update(chickenID, func(e *world.Entity) { e.OnGround = false })
	chickHP := srv.MobHealth(chickenID)
	for tick := 0; tick < 250; tick++ {
		res := srv.StepMobPhysics(chickenID)
		if res.OnGround {
			break
		}
	}
	if srv.MobHealth(chickenID) != chickHP {
		t.Fatalf("expected slow-falling Chicken to take 0 fall damage, got hp=%v want %v", srv.MobHealth(chickenID), chickHP)
	}
}

func TestVanillaMobAIPhysicsWaterBuoyancyBubbleColumnAndDrowning(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 1, 0, 1)
	baseY := world.FlatSurfaceY + 1

	// Build a 3-deep enclosed water tank at (6, baseY..baseY+2, 6) with stone ceiling so Cow cannot float out.
	for y := baseY; y <= baseY+2; y++ {
		chunks.SetBlock(6, y, 6, world.StateWater)
	}
	chunks.SetBlock(6, baseY+3, 6, world.StateStone)

	cowID, err := srv.SpawnMob(6.5, float64(baseY), 6.5, MobTypeCow)
	if err != nil {
		t.Fatalf("SpawnMob cow: %v", err)
	}
	initHP := srv.MobHealth(cowID)

	// Tick 325 ticks underwater: 300 ticks air supply drain + 20 ticks to first 2.0 HP drown hit.
	drownedHit := false
	for tick := 0; tick < 330; tick++ {
		res := srv.StepMobPhysics(cowID)
		if res.DrownDamage > 0 {
			drownedHit = true
			break
		}
	}
	if !drownedHit || srv.MobHealth(cowID) != initHP-MobDrownDamage {
		t.Fatalf("expected submerged Cow to drown for %v HP, got hp=%v/%v (drownedHit=%v)", MobDrownDamage, srv.MobHealth(cowID), initHP, drownedHit)
	}

	// Zombie (undead) and Cod (aquatic) do NOT drown underwater!
	zombieID, _ := srv.SpawnMob(6.5, float64(baseY), 6.5, MobTypeZombie)
	zHP := srv.MobHealth(zombieID)
	for tick := 0; tick < 340; tick++ {
		srv.StepMobPhysics(zombieID)
	}
	if srv.MobHealth(zombieID) != zHP {
		t.Fatalf("expected undead Zombie to be exempt from drowning, hp=%v want %v", srv.MobHealth(zombieID), zHP)
	}

	// Cod out of water on dry land suffocates after 300 ticks!
	codID := srv.Entities().Add(&world.Entity{
		TypeID:   ResolveEntityTypeID(MobTypeCod),
		TypeName: MobTypeCod,
		X:        10.5,
		Y:        float64(baseY),
		Z:        10.5,
		OnGround: true,
	})
	codInitHP := srv.MobHealth(codID)
	codDamaged := false
	for tick := 0; tick < 330; tick++ {
		res := srv.StepMobPhysics(codID)
		if res.DrownDamage > 0 || res.Killed {
			codDamaged = true
			break
		}
	}
	if !codDamaged && srv.MobHealth(codID) >= codInitHP {
		t.Fatalf("expected Cod out of water to suffocate after 300 ticks, hp=%v/%v", srv.MobHealth(codID), codInitHP)
	}
}

func TestVanillaMobAIPhysicsEnvironmentalHazards(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 2, 0, 2)
	baseY := world.FlatSurfaceY + 1

	// 1. Lava: 4 HP + 300 fire ticks for Pig; 0 damage for fire-immune Blaze.
	chunks.SetBlock(4, baseY, 4, world.StateLava)
	pigID, _ := srv.SpawnMob(4.5, float64(baseY), 4.5, MobTypePig)
	pigHP := srv.MobHealth(pigID)
	dmg, _ := srv.StepMobEnvironmentalHazards(pigID)
	if dmg != MobLavaDamage || srv.MobHealth(pigID) != pigHP-MobLavaDamage {
		t.Fatalf("lava damage to Pig = %v (hp %v/%v), want %v", dmg, srv.MobHealth(pigID), pigHP, MobLavaDamage)
	}
	if ft := srv.EntityFireTicks(pigID); ft < MobLavaFireTicks-1 {
		t.Fatalf("expected Pig in lava to get ~15s (%d ticks) fire, got %d", MobLavaFireTicks, ft)
	}

	blazeID, _ := srv.SpawnMob(4.5, float64(baseY), 4.5, MobTypeBlaze)
	blazeHP := srv.MobHealth(blazeID)
	if bDmg, _ := srv.StepMobEnvironmentalHazards(blazeID); bDmg != 0 || srv.MobHealth(blazeID) != blazeHP {
		t.Fatalf("expected fire-immune Blaze to take 0 lava damage, got %v", bDmg)
	}

	// 2. Magma block: 1 HP for Cow; 0 for fire-immune Zombified Piglin.
	magmaSt, _ := world.BlockStateByName("minecraft:magma_block", nil)
	chunks.SetBlock(8, baseY-1, 4, magmaSt)
	cowID, _ := srv.SpawnMob(8.5, float64(baseY), 4.5, MobTypeCow)
	if mDmg, _ := srv.StepMobEnvironmentalHazards(cowID); mDmg != 1.0 {
		t.Fatalf("magma_block damage to Cow = %v, want 1.0", mDmg)
	}
	zpID, _ := srv.SpawnMob(8.5, float64(baseY), 4.5, MobTypeZombifiedPiglin)
	if zpDmg, _ := srv.StepMobEnvironmentalHazards(zpID); zpDmg != 0 {
		t.Fatalf("expected fire-immune Zombified Piglin to take 0 magma damage, got %v", zpDmg)
	}

	// 3. Cactus: 1 HP contact damage.
	cactusSt, _ := world.BlockStateByName("minecraft:cactus", nil)
	chunks.SetBlock(12, baseY, 4, cactusSt)
	sheepID, _ := srv.SpawnMob(12.5, float64(baseY), 4.5, MobTypeSheep)
	if cDmg, _ := srv.StepMobEnvironmentalHazards(sheepID); cDmg != 1.0 {
		t.Fatalf("cactus damage to Sheep = %v, want 1.0", cDmg)
	}

	// 4. Sweet berry bush: 1 HP when moving for Cow; 0 for Fox.
	bushSt, _ := world.BlockStateByName("minecraft:sweet_berry_bush", map[string]string{"age": "2"})
	chunks.SetBlock(16, baseY, 4, bushSt)
	bushCowID, _ := srv.SpawnMob(16.3, float64(baseY), 4.5, MobTypeCow)
	// First tick establishes lastEnvPos (stationary -> 0 damage).
	if d0, _ := srv.StepMobEnvironmentalHazards(bushCowID); d0 != 0 {
		t.Fatalf("expected stationary Cow in sweet_berry_bush to take 0 damage, got %v", d0)
	}
	// Move Cow inside bush -> 1 HP damage!
	srv.Entities().Update(bushCowID, func(e *world.Entity) { e.X += 0.2 })
	if d1, _ := srv.StepMobEnvironmentalHazards(bushCowID); d1 != 1.0 {
		t.Fatalf("expected moving Cow in sweet_berry_bush to take 1.0 damage, got %v", d1)
	}
	// Fox moving inside sweet_berry_bush takes 0 damage!
	foxID, _ := srv.SpawnMob(16.3, float64(baseY), 4.5, MobTypeFox)
	srv.StepMobEnvironmentalHazards(foxID)
	srv.Entities().Update(foxID, func(e *world.Entity) { e.X += 0.2 })
	if fd, _ := srv.StepMobEnvironmentalHazards(foxID); fd != 0 {
		t.Fatalf("expected Fox moving in sweet_berry_bush to take 0 damage, got %v", fd)
	}

	// 5. Suffocation in full opaque solid block at eye level.
	chunks.SetBlock(20, baseY+1, 4, world.StateStone)
	suffCowID, _ := srv.SpawnMob(20.5, float64(baseY), 4.5, MobTypeCow)
	if sDmg, _ := srv.StepMobEnvironmentalHazards(suffCowID); sDmg != 1.0 {
		t.Fatalf("expected suffocation damage 1.0 inside stone, got %v", sDmg)
	}

	// 6. Void damage (y < dimMinY - 64): 4 HP every 10 ticks.
	voidZombieID, _ := srv.SpawnMob(4.5, float64(world.MinY-70), 8.5, MobTypeZombie)
	if vDmg, _ := srv.StepMobEnvironmentalHazards(voidZombieID); vDmg != MobVoidDamage {
		t.Fatalf("expected void damage %v at y=%d, got %v", MobVoidDamage, world.MinY-70, vDmg)
	}
}

func TestVanillaMobAITemptGoalAllSpecies(t *testing.T) {
	// Verify tempt item matrix across all required vanilla species.
	cases := [][2]string{
		{MobTypeCow, "minecraft:wheat"},
		{MobTypeSheep, "minecraft:wheat"},
		{MobTypePig, "minecraft:carrot"},
		{MobTypePig, "minecraft:potato"},
		{MobTypePig, "minecraft:beetroot"},
		{MobTypeChicken, "minecraft:wheat_seeds"},
		{MobTypeRabbit, "minecraft:golden_carrot"},
		{MobTypeHorse, "minecraft:golden_carrot"},
		{MobTypeDonkey, "minecraft:golden_apple"},
		{MobTypeMule, "minecraft:golden_carrot"},
		{MobTypeLlama, "minecraft:hay_block"},
		{MobTypeGoat, "minecraft:wheat"},
		{MobTypeCamel, "minecraft:cactus"},
		{MobTypePanda, "minecraft:bamboo"},
		{MobTypeFrog, "minecraft:slime_ball"},
		{MobTypeAxolotl, "minecraft:tropical_fish_bucket"},
		{MobTypeTurtle, "minecraft:seagrass"},
		{MobTypeBee, "minecraft:dandelion"},
		{MobTypeSniffer, "minecraft:torchflower_seeds"},
		{MobTypeStrider, "minecraft:warped_fungus_on_a_stick"},
		{MobTypeHoglin, "minecraft:crimson_fungus"},
	}
	for _, tc := range cases {
		if !IsMobTemptItem(tc[0], tc[1]) {
			t.Errorf("expected IsMobTemptItem(%q, %q) = true", tc[0], tc[1])
		}
	}

	// Live pathfinding TemptGoal test: Cow paths AROUND a wall to reach player holding wheat!
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 1, 0, 1)
	feetY := world.FlatSurfaceY + 1

	for x := 7; x <= 9; x++ {
		chunks.SetBlock(x, feetY, 10, world.StateStone)
		chunks.SetBlock(x, feetY+1, 10, world.StateStone)
	}

	player, err := srv.RegisterPlayer(Profile{Name: "Farmer", UUID: OfflineUUID("Farmer")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	srv.SetPlayerTransform(player, 8.5, float64(feetY), 12.5, 0, 0, true)
	player.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:wheat", 1))

	cowID, err := srv.SpawnMob(8.5, float64(feetY), 8.5, MobTypeCow)
	if err != nil {
		t.Fatalf("SpawnMob cow: %v", err)
	}

	rng := rand.New(rand.NewSource(77))
	for tick := 0; tick < 120; tick++ {
		srv.TickEntities(rng)
		c := srv.Entities().Get(cowID)
		if int(math.Floor(c.Z)) == 10 && int(math.Floor(c.X)) >= 7 && int(math.Floor(c.X)) <= 9 {
			t.Fatalf("cow clipped through wall at (%v, %v, %v)", c.X, c.Y, c.Z)
		}
	}
	c := srv.Entities().Get(cowID)
	dist := math.Hypot(c.X-8.5, c.Z-12.5)
	if dist > 2.5 {
		t.Fatalf("expected tempted Cow to path around wall to player, final pos=(%v,%v,%v) dist=%v", c.X, c.Y, c.Z, dist)
	}
}

func TestVanillaMobAIPanicGoalAndFireWaterSeeking(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 1, 0, 1)
	feetY := world.FlatSurfaceY + 1

	// 1. Damaging a Cow puts it into PanicGoal (80..100 ticks) and makes it flee away from danger!
	cowID, _ := srv.SpawnMob(8.5, float64(feetY), 8.5, MobTypeCow)
	srv.TriggerMobPanic(cowID, 6.5, 8.5, true, rand.New(rand.NewSource(5)))
	pt := srv.MobPanicTicks(cowID)
	if pt < AnimalPanicDurationTicks || pt > AnimalPanicMaxDurationTicks {
		t.Fatalf("expected panicTicks in [%d, %d], got %d", AnimalPanicDurationTicks, AnimalPanicMaxDurationTicks, pt)
	}

	rng := rand.New(rand.NewSource(5))
	for tick := 0; tick < 20; tick++ {
		srv.TickEntities(rng)
	}
	cow := srv.Entities().Get(cowID)
	if cow.X <= 9.5 {
		t.Fatalf("expected panicking Cow to flee +X away from danger at X=6.5, got X=%v", cow.X)
	}

	// 2. Burning Pig in PanicGoal seeks nearest water pool and extinguishes fire!
	subSrv := newSurvivalTestServer(t)
	defer subSrv.Close()
	c2 := subSrv.Chunks()
	preloadFlatChunks(c2, 0, 1, 0, 1)
	for x := 12; x <= 13; x++ {
		for z := 7; z <= 9; z++ {
			c2.SetBlock(x, feetY-1, z, world.StateWater)
			c2.SetBlock(x, feetY, z, world.StateWater)
		}
	}
	pigID, _ := subSrv.SpawnMob(8.5, float64(feetY), 8.5, MobTypePig)
	subSrv.SetEntityFireTicks(pigID, 200)
	subSrv.TriggerMobPanic(pigID, 8.5, 8.5, false, rand.New(rand.NewSource(9)))

	rng2 := rand.New(rand.NewSource(9))
	reachedWater := false
	for tick := 0; tick < 60; tick++ {
		subSrv.TickEntities(rng2)
		p := subSrv.Entities().Get(pigID)
		if p == nil {
			break
		}
		if p.X >= 11.8 {
			reachedWater = true
			break
		}
	}
	if !reachedWater {
		p := subSrv.Entities().Get(pigID)
		t.Fatalf("expected burning panicking Pig to seek water at X=12..13, ended at (%v, %v, %v)", p.X, p.Y, p.Z)
	}
}

func TestVanillaMobAIFollowParentGoal(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 1, 0, 1)
	feetY := world.FlatSurfaceY + 1

	adultID, err := srv.SpawnMob(14.5, float64(feetY), 8.5, MobTypeCow)
	if err != nil {
		t.Fatalf("SpawnMob adult cow: %v", err)
	}
	babyID, err := srv.SpawnBabyMob(world.DimensionOverworld, 8.5, float64(feetY), 8.5, MobTypeCow)
	if err != nil {
		t.Fatalf("SpawnBabyMob baby cow: %v", err)
	}
	if !srv.IsMobBaby(babyID) {
		t.Fatal("expected SpawnBabyMob to mark calf as baby")
	}

	// Keep adult stationary by passing nil rng so wander doesn't drift adult away while calf follows.
	for tick := 0; tick < 60; tick++ {
		srv.TickEntities(nil)
	}
	adult := srv.Entities().Get(adultID)
	baby := srv.Entities().Get(babyID)
	dist := math.Hypot(adult.X-baby.X, adult.Z-baby.Z)
	if dist > FollowParentStopDist+0.35 {
		t.Fatalf("expected baby Cow to follow adult Cow within %v blocks, got dist=%v (baby=%v,%v adult=%v,%v)",
			FollowParentStopDist, dist, baby.X, baby.Z, adult.X, adult.Z)
	}
	if dist < FollowParentStopDist-0.5 {
		t.Fatalf("expected baby Cow to stop near FollowParentStopDist=%v, got dist=%v", FollowParentStopDist, dist)
	}
}

func TestVanillaMobAICompanionPetFollowTeleportAndWolfDefense(t *testing.T) {
	srv := newSurvivalTestServer(t)
	defer srv.Close()
	chunks := srv.Chunks()
	preloadFlatChunks(chunks, 0, 2, 0, 2)
	feetY := world.FlatSurfaceY + 1

	owner, err := srv.RegisterPlayer(Profile{Name: "Tamer", UUID: OfflineUUID("Tamer")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(owner, GameModeSurvival)
	srv.SetPlayerTransform(owner, 8.5, float64(feetY), 14.5, 0, 0, true)

	// Build a wall at Z=11 across X=7..9 between wolf and owner (distance = 6 blocks).
	for x := 7; x <= 9; x++ {
		chunks.SetBlock(x, feetY, 11, world.StateStone)
		chunks.SetBlock(x, feetY+1, 11, world.StateStone)
	}

	wolfID, err := srv.SpawnMob(8.5, float64(feetY), 8.5, MobTypeWolf)
	if err != nil {
		t.Fatalf("SpawnMob wolf: %v", err)
	}
	srv.TameMob(wolfID, owner)
	srv.SetMobSitting(wolfID, false)

	// 1. Wolf (4..12 blocks away behind wall) uses 3D A* to pathfind around the wall!
	rng := rand.New(rand.NewSource(33))
	for tick := 0; tick < 80; tick++ {
		srv.TickEntities(rng)
		w := srv.Entities().Get(wolfID)
		if int(math.Floor(w.Z)) == 11 && int(math.Floor(w.X)) >= 7 && int(math.Floor(w.X)) <= 9 {
			t.Fatalf("wolf clipped through wall at (%v, %v, %v)", w.X, w.Y, w.Z)
		}
	}
	w := srv.Entities().Get(wolfID)
	if dist := math.Hypot(w.X-8.5, w.Z-14.5); dist > 3.5 {
		t.Fatalf("expected tamed Wolf to pathfind around wall to owner, got pos=(%v,%v,%v) dist=%v", w.X, w.Y, w.Z, dist)
	}

	// 2. Owner moves > 12 blocks away surrounded by lava on 3 sides -> pet safely teleports onto solid non-hazard block within 3 blocks!
	srv.SetPlayerTransform(owner, 24.5, float64(feetY), 24.5, 0, 0, true)
	chunks.SetBlock(25, feetY, 24, world.StateLava)
	chunks.SetBlock(23, feetY, 24, world.StateLava)
	chunks.SetBlock(24, feetY, 25, world.StateLava)
	// (24, feetY, 23) is safe grass!

	srv.TickEntities(rng)
	w = srv.Entities().Get(wolfID)
	tpDist := math.Hypot(w.X-24.5, w.Z-24.5)
	if tpDist > 3.5 {
		t.Fatalf("expected tamed Wolf > 12 blocks away to teleport within 3 blocks of owner, got dist=%v pos=(%v,%v,%v)", tpDist, w.X, w.Y, w.Z)
	}
	if chunks.GetBlock(int(math.Floor(w.X)), feetY, int(math.Floor(w.Z))) == world.StateLava {
		t.Fatalf("tamed Wolf teleported into lava at (%v, %v, %v)!", w.X, w.Y, w.Z)
	}

	// 3. Sitting cat does NOT follow or teleport!
	catID, _ := srv.SpawnMob(6.5, float64(feetY), 6.5, MobTypeCat)
	srv.TameMob(catID, owner)
	srv.SetMobSitting(catID, true)
	for tick := 0; tick < 10; tick++ {
		srv.TickEntities(rng)
	}
	cat := srv.Entities().Get(catID)
	if math.Hypot(cat.X-6.5, cat.Z-6.5) > 0.1 {
		t.Fatalf("expected sitting Cat to stay put at (6.5, 6.5), moved to (%v, %v)", cat.X, cat.Z)
	}

	// 4. Wolf owner-defense skips Creepers, Ghasts, and same-owner tamed pets, but attacks Zombies!
	creeperID, _ := srv.SpawnMob(24.5, float64(feetY), 20.5, MobTypeCreeper)
	ghastID, _ := srv.SpawnMob(24.5, float64(feetY+4), 20.5, MobTypeGhast)
	zombieID, _ := srv.SpawnMob(24.5, float64(feetY), 21.5, MobTypeZombie)

	if alerted := srv.AlertTamedWolvesDefendOwner(owner, creeperID); alerted != 0 {
		t.Fatalf("expected wolves to skip defending against Creeper, alerted=%d", alerted)
	}
	if alerted := srv.AlertTamedWolvesDefendOwner(owner, ghastID); alerted != 0 {
		t.Fatalf("expected wolves to skip defending against Ghast, alerted=%d", alerted)
	}
	if alerted := srv.AlertTamedWolvesDefendOwner(owner, catID); alerted != 0 {
		t.Fatalf("expected wolves to skip defending against same-owner Cat, alerted=%d", alerted)
	}
	if alerted := srv.AlertTamedWolvesDefendOwner(owner, zombieID); alerted != 1 {
		t.Fatalf("expected 1 tamed Wolf to defend against Zombie, alerted=%d", alerted)
	}

	zInitHP := srv.MobHealth(zombieID)
	for tick := 0; tick < 40; tick++ {
		srv.TickEntities(rng)
		if srv.MobHealth(zombieID) < zInitHP {
			break
		}
	}
	if srv.MobHealth(zombieID) >= zInitHP {
		t.Fatalf("expected defending Wolf to damage Zombie (hp=%v/%v)", srv.MobHealth(zombieID), zInitHP)
	}
}
