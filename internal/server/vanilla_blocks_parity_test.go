package server

import (
	"math/rand"
	"testing"

	"regionio/internal/world"
)

func newVanillaBlocksTestServer(t *testing.T) (*Server, *PlayerSession, *world.Cache) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	sess, err := srv.RegisterPlayer(Profile{
		Name: "BlockTester",
		UUID: OfflineUUID("BlockTester"),
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
	return srv, sess, cache
}

func countDroppedItems(srv *Server, itemID string) int32 {
	var total int32
	for _, e := range srv.entities.All() {
		if e.TypeName == "minecraft:item" && e.Item.ResolvedID() == itemID {
			total += e.Item.Count
		}
	}
	return total
}

func TestApplyBlockUpdateResultCascadedDropsAndPushUps(t *testing.T) {
	srv, sess, cache := newVanillaBlocksTestServer(t)
	y := world.FlatSurfaceY + 2

	stoneSt, _ := world.DefaultBlockStateID("minecraft:stone")
	torchSt, _ := world.DefaultBlockStateID("minecraft:torch")
	railSt, _ := world.DefaultBlockStateID("minecraft:rail")
	wireSt, _ := world.DefaultBlockStateID("minecraft:redstone_wire")
	carpetSt, _ := world.DefaultBlockStateID("minecraft:red_carpet")
	poppySt, _ := world.DefaultBlockStateID("minecraft:poppy")
	dirtSt, _ := world.DefaultBlockStateID("minecraft:dirt")

	// Support blocks with fragile blocks sitting on top of them.
	cache.SetBlock(10, y, 10, stoneSt)
	cache.SetBlock(10, y+1, 10, torchSt)

	cache.SetBlock(12, y, 10, stoneSt)
	cache.SetBlock(12, y+1, 10, railSt)

	cache.SetBlock(14, y, 10, stoneSt)
	cache.SetBlock(14, y+1, 10, wireSt)

	cache.SetBlock(16, y, 10, stoneSt)
	cache.SetBlock(16, y+1, 10, carpetSt)

	cache.SetBlock(18, y, 10, dirtSt)
	cache.SetBlock(18, y+1, 10, poppySt)

	// Break each support block in Survival and verify cascaded support-broken items drop.
	for _, bx := range []int{10, 12, 14, 16, 18} {
		if broken, _ := srv.BreakBlock(sess, bx, y, 10, PlayerActionStopDestroyBlock); !broken {
			t.Fatalf("BreakBlock(%d, %d, 10) failed", bx, y)
		}
	}

	wantDrops := []string{
		"minecraft:torch",
		"minecraft:rail",
		"minecraft:redstone",
		"minecraft:red_carpet",
		"minecraft:poppy",
	}
	for _, id := range wantDrops {
		if got := countDroppedItems(srv, id); got < 1 {
			t.Errorf("expected cascaded drop %q >= 1, got %d", id, got)
		}
	}

	// Verify breaking the upper half of a door drops exactly 1 door (no double-drop from partner break).
	lowerDoor, _ := world.BlockStateByName("minecraft:oak_door", map[string]string{
		"facing": "north", "half": "lower", "hinge": "left", "open": "false", "powered": "false",
	})
	upperDoor, _ := world.BlockStateByName("minecraft:oak_door", map[string]string{
		"facing": "north", "half": "upper", "hinge": "left", "open": "false", "powered": "false",
	})
	cache.SetBlock(22, y, 10, stoneSt)
	cache.SetBlock(22, y+1, 10, lowerDoor)
	cache.SetBlock(22, y+2, 10, upperDoor)
	if broken, _ := srv.BreakBlock(sess, 22, y+2, 10, PlayerActionStopDestroyBlock); !broken {
		t.Fatal("BreakBlock upper door failed")
	}
	if got := countDroppedItems(srv, "minecraft:oak_door"); got != 1 {
		t.Fatalf("breaking upper door dropped %d oak_door items, want 1", got)
	}

	// Verify ApplyBlockUpdateResult spawns explicit res.Drops and applies res.EntityPushUps.
	pigID, err := srv.SpawnMob(30.5, float64(y)+0.9375, 10.5, "minecraft:pig")
	if err != nil {
		t.Fatalf("SpawnMob pig: %v", err)
	}
	srv.ApplyBlockUpdateResult(world.DimensionOverworld, world.BlockUpdateResult{
		Drops: []world.BlockPosDrop{{
			Pos:   world.BlockPos{X: 30, Y: y + 1, Z: 10},
			Stack: world.NewNamedItemStack("minecraft:kelp", 2),
		}},
		EntityPushUps: []world.EntityPushUp{{
			Pos:     world.BlockPos{X: 30, Y: y, Z: 10},
			OldTopY: 0.9375,
			NewTopY: 1.0,
		}},
	})
	if got := countDroppedItems(srv, "minecraft:kelp"); got != 2 {
		t.Fatalf("ApplyBlockUpdateResult kelp drops = %d, want 2", got)
	}
	if pig := srv.entities.Get(pigID); pig == nil || pig.Y < float64(y)+1.0 {
		t.Fatalf("expected pig Y >= %v after EntityPushUp, got %+v", float64(y)+1.0, pig)
	}
}

func TestResolvePlacedBlockStateOrientations(t *testing.T) {
	srv, sess, _ := newVanillaBlocksTestServer(t)
	// Yaw=0 -> player looks south (+Z), so oppHorizFacing="north", horizLookDir="south".
	_ = srv.TeleportPlayer(sess, 0, float64(world.FlatSurfaceY+1), 0, 0, 0)

	// 1. Axis blocks across X, Y, Z faces.
	axisBlocks := []string{
		"minecraft:oak_log",
		"minecraft:oak_wood",
		"minecraft:stripped_oak_log",
		"minecraft:stripped_oak_wood",
		"minecraft:crimson_stem",
		"minecraft:warped_hyphae",
		"minecraft:bamboo_block",
		"minecraft:stripped_bamboo_block",
		"minecraft:quartz_pillar",
		"minecraft:purpur_pillar",
		"minecraft:deepslate",
		"minecraft:basalt",
		"minecraft:polished_basalt",
		"minecraft:bone_block",
		"minecraft:hay_block",
		"minecraft:ochre_froglight",
		"minecraft:verdant_froglight",
		"minecraft:pearlescent_froglight",
		"minecraft:iron_chain",
		"minecraft:copper_chain",
		"minecraft:muddy_mangrove_roots",
	}
	faceToAxis := []struct {
		face int32
		want string
	}{
		{0, "y"}, {1, "y"}, {2, "z"}, {3, "z"}, {4, "x"}, {5, "x"},
	}
	for _, name := range axisBlocks {
		base, ok := world.DefaultBlockStateID(name)
		if !ok {
			t.Fatalf("missing default state for %s", name)
		}
		for _, tc := range faceToAxis {
			got := srv.ResolvePlacedBlockState(sess, base, tc.face)
			if axis := world.BlockProperties(got)["axis"]; axis != tc.want {
				t.Errorf("%s face=%d axis=%q, want %q", name, tc.face, axis, tc.want)
			}
		}
	}

	// 2. Trapdoors: floor (up) -> bottom + oppHorizFacing; ceiling (down) -> top; wall (east) with cursorY > 0.5 -> top + east.
	tdBase, _ := world.DefaultBlockStateID("minecraft:oak_trapdoor")
	tdFloor := srv.ResolvePlacedBlockStateWithCursor(sess, tdBase, 1, 0.2)
	if p := world.BlockProperties(tdFloor); p["facing"] != "north" || p["half"] != "bottom" || p["open"] != "false" {
		t.Fatalf("trapdoor floor props = %v, want facing=north half=bottom open=false", p)
	}
	tdCeil := srv.ResolvePlacedBlockStateWithCursor(sess, tdBase, 0, 0.2)
	if p := world.BlockProperties(tdCeil); p["facing"] != "north" || p["half"] != "top" || p["open"] != "false" {
		t.Fatalf("trapdoor ceiling props = %v, want facing=north half=top open=false", p)
	}
	tdWallTop := srv.ResolvePlacedBlockStateWithCursor(sess, tdBase, 5, 0.8)
	if p := world.BlockProperties(tdWallTop); p["facing"] != "east" || p["half"] != "top" || p["open"] != "false" {
		t.Fatalf("trapdoor wall top props = %v, want facing=east half=top open=false", p)
	}

	// 3. Levers & buttons: floor/ceiling/wall.
	for _, name := range []string{"minecraft:lever", "minecraft:oak_button", "minecraft:stone_button"} {
		base, _ := world.DefaultBlockStateID(name)
		fl := srv.ResolvePlacedBlockState(sess, base, 1)
		if p := world.BlockProperties(fl); p["face"] != "floor" || p["facing"] != "south" {
			t.Errorf("%s floor props = %v, want face=floor facing=south", name, p)
		}
		cl := srv.ResolvePlacedBlockState(sess, base, 0)
		if p := world.BlockProperties(cl); p["face"] != "ceiling" || p["facing"] != "south" {
			t.Errorf("%s ceiling props = %v, want face=ceiling facing=south", name, p)
		}
		wl := srv.ResolvePlacedBlockState(sess, base, 4)
		if p := world.BlockProperties(wl); p["face"] != "wall" || p["facing"] != "west" {
			t.Errorf("%s wall props = %v, want face=wall facing=west", name, p)
		}
	}

	// 4. Horizontal facing blocks (oppHorizFacing = "north" when player faces south).
	horizBlocks := []string{
		"minecraft:repeater",
		"minecraft:comparator",
		"minecraft:white_glazed_terracotta",
		"minecraft:carved_pumpkin",
		"minecraft:jack_o_lantern",
		"minecraft:loom",
		"minecraft:stonecutter",
		"minecraft:lectern",
		"minecraft:beehive",
		"minecraft:bee_nest",
	}
	for _, name := range horizBlocks {
		base, _ := world.DefaultBlockStateID(name)
		got := srv.ResolvePlacedBlockState(sess, base, 1)
		if gotFacing := world.BlockProperties(got)["facing"]; gotFacing != "north" {
			t.Errorf("%s facing = %q, want north", name, gotFacing)
		}
	}

	// 5. Face-directional blocks: end_rod, lightning_rod, amethyst_cluster, small_amethyst_bud.
	for _, name := range []string{"minecraft:end_rod", "minecraft:lightning_rod", "minecraft:amethyst_cluster", "minecraft:small_amethyst_bud"} {
		base, _ := world.DefaultBlockStateID(name)
		got := srv.ResolvePlacedBlockState(sess, base, 4) // west
		if gotFacing := world.BlockProperties(got)["facing"]; gotFacing != "west" {
			t.Errorf("%s facing on west face = %q, want west", name, gotFacing)
		}
	}

	// 6. Ladder: facing from horizontal wall face.
	ladderBase, _ := world.DefaultBlockStateID("minecraft:ladder")
	if got := world.BlockProperties(srv.ResolvePlacedBlockState(sess, ladderBase, 3))["facing"]; got != "south" {
		t.Fatalf("ladder on south face facing = %q, want south", got)
	}

	// 7. Standing vs wall signs.
	signBase, _ := world.DefaultBlockStateID("minecraft:oak_sign")
	standing := srv.ResolvePlacedBlockState(sess, signBase, 1) // up
	if world.BlockName(standing) != "minecraft:oak_sign" || world.BlockProperties(standing)["rotation"] != "8" {
		t.Fatalf("standing sign state = %s props=%v, want oak_sign rotation=8", world.BlockName(standing), world.BlockProperties(standing))
	}
	wall := srv.ResolvePlacedBlockState(sess, signBase, 5) // east
	if world.BlockName(wall) != "minecraft:oak_wall_sign" || world.BlockProperties(wall)["facing"] != "east" {
		t.Fatalf("wall sign state = %s props=%v, want oak_wall_sign facing=east", world.BlockName(wall), world.BlockProperties(wall))
	}
}

func TestBreakBlockLifecycleHooks(t *testing.T) {
	srv, sess, cache := newVanillaBlocksTestServer(t)
	y := world.FlatSurfaceY + 2
	rng := rand.New(rand.NewSource(42))

	// 1. Spawner broken in survival without Silk Touch -> spawns 15..43 XP and 0 items.
	spawnerSt, _ := world.DefaultBlockStateID("minecraft:spawner")
	cache.SetBlock(5, y, 5, spawnerSt)
	_, _ = srv.EnsureMobSpawnerAt(world.DimensionOverworld, 5, y, 5)
	if broken, dropID := srv.BreakBlock(sess, 5, y, 5, PlayerActionStopDestroyBlock); !broken || dropID != 0 {
		t.Fatalf("BreakBlock(spawner) = (%v, %d), want (true, 0)", broken, dropID)
	}
	var xpTotal int32
	orbs := srv.xpOrbState()
	orbs.mu.Lock()
	for id, v := range orbs.values {
		cnt := orbs.counts[id]
		if cnt <= 0 {
			cnt = 1
		}
		xpTotal += v * cnt
	}
	orbs.mu.Unlock()
	if xpTotal < 15 || xpTotal > 43 {
		t.Fatalf("spawner break XP = %d, want 15..43", xpTotal)
	}

	// 2. Beehive broken with Silk Touch preserves honey_level & bees in dropped metadata.
	hiveSt, _ := world.BlockStateByName("minecraft:beehive", map[string]string{"facing": "north", "honey_level": "4"})
	cache.SetBlock(8, y, 5, hiveSt)
	be := srv.GetOrCreateBeehive(world.DimensionOverworld, 8, y, 5)
	mgr := srv.BeeStates()
	mgr.mu.Lock()
	be.Occupants = []BeehiveOccupant{
		{TypeName: MobTypeBee, HasNectar: true, MinOccupationTicks: BeeMinOccupationTicksNectar, Health: DefaultBeeMaxHealth},
		{TypeName: MobTypeBee, HasNectar: false, MinOccupationTicks: BeeMinOccupationTicksNoNectar, Health: DefaultBeeMaxHealth},
		{TypeName: MobTypeBee, HasNectar: false, MinOccupationTicks: BeeMinOccupationTicksNoNectar, Health: DefaultBeeMaxHealth},
	}
	mgr.mu.Unlock()
	heldSlot := sess.HeldInventorySlot()
	sess.SetInventorySlot(heldSlot, world.NewNamedItemStack("minecraft:diamond_axe", 1))
	SetSlotItemMeta(sess, heldSlot, ItemMeta{Enchantments: map[string]int{"minecraft:silk_touch": 1}})

	broken, hiveDropID := srv.BreakBlock(sess, 8, y, 5, PlayerActionStopDestroyBlock)
	if !broken || hiveDropID <= 0 {
		t.Fatalf("BreakBlock(beehive silk) = (%v, %d), want (true, >0)", broken, hiveDropID)
	}
	ft := srv.fishingTracker()
	ft.mu.Lock()
	hiveMeta := ft.droppedMeta[hiveDropID].CustomName
	ft.mu.Unlock()
	honeyLvl, occs := ParseBeehiveItemMeta(hiveMeta)
	if honeyLvl != 4 || len(occs) != 3 {
		t.Fatalf("silk touch beehive drop meta = %q -> (honey=%d, bees=%d), want (4, 3)", hiveMeta, honeyLvl, len(occs))
	}

	// Clear silk touch for subsequent breaks.
	sess.SetInventorySlot(heldSlot, world.ItemStack{})
	SetSlotItemMeta(sess, heldSlot, ItemMeta{})

	// 3. Creaking heart broken in survival without Silk Touch drops resin_clump and starts Creaking teardown.
	heartSt, _ := world.DefaultBlockStateID(CreakingHeartBlockID)
	cache.SetBlock(11, y, 5, heartSt)
	creakID, err := srv.SpawnMob(12.5, float64(y), 5.5, "minecraft:creaking")
	if err == nil && creakID > 0 {
		cm := srv.creakingRabbitMgr()
		cm.mu.Lock()
		cm.hearts[creakingBlockKey{dim: world.DimensionOverworld, x: 11, y: y, z: 5}] = &CreakingHeartState{
			Dimension:        world.DimensionOverworld,
			X:                11,
			Y:                y,
			Z:                5,
			Natural:          true,
			LinkedCreakingID: creakID,
		}
		cm.mu.Unlock()
	}
	if broken, dropID := srv.BreakBlock(sess, 11, y, 5, PlayerActionStopDestroyBlock); !broken || dropID <= 0 {
		t.Fatalf("BreakBlock(creaking_heart) = (%v, %d), want (true, >0)", broken, dropID)
	}
	if got := countDroppedItems(srv, ResinClumpItemID); got < 1 {
		t.Fatalf("expected resin_clump drop from creaking_heart break, got %d", got)
	}

	// 4. Shulker anchored to block relocates/teleports when its anchor block breaks.
	stoneSt, _ := world.DefaultBlockStateID("minecraft:stone")
	cache.SetBlock(15, y, 5, stoneSt)
	cache.SetBlock(16, y+1, 5, stoneSt)
	shulkerID, err := srv.SpawnShulker(world.DimensionOverworld, 15.5, float64(y+1), 5.5)
	if err != nil {
		t.Fatalf("SpawnShulker: %v", err)
	}
	sm := srv.shulkerMgr()
	sm.mu.Lock()
	if st := sm.shulkers[shulkerID]; st != nil {
		st.AnchorX, st.AnchorY, st.AnchorZ = 15, y, 5
	}
	sm.mu.Unlock()
	if broken, _ := srv.BreakBlock(sess, 15, y, 5, PlayerActionStopDestroyBlock); !broken {
		t.Fatal("BreakBlock shulker anchor failed")
	}
	sm.mu.RLock()
	stAfter := sm.shulkers[shulkerID]
	anchorUnchanged := stAfter != nil && stAfter.AnchorX == 15 && stAfter.AnchorY == y && stAfter.AnchorZ == 5
	sm.mu.RUnlock()
	if anchorUnchanged {
		t.Fatalf("expected shulker anchored at (15,%d,5) to re-attach or teleport after anchor break", y)
	}

	// 5. Fence with leash knot broken unleashes mob and drops lead.
	fenceSt, _ := world.DefaultBlockStateID("minecraft:oak_fence")
	cache.SetBlock(20, y, 5, fenceSt)
	cowID, err := srv.SpawnMob(21.5, float64(y), 5.5, "minecraft:cow")
	if err != nil {
		t.Fatalf("SpawnMob cow: %v", err)
	}
	if !srv.LeashMobToEntity(cowID, sess.EntityID) {
		t.Fatal("LeashMobToEntity failed")
	}
	if _, tied := srv.TieLeashedMobsToFence(sess, world.DimensionOverworld, 20, y, 5); tied != 1 {
		t.Fatalf("TieLeashedMobsToFence tied = %d, want 1", tied)
	}
	if broken, _ := srv.BreakBlock(sess, 20, y, 5, PlayerActionStopDestroyBlock); !broken {
		t.Fatal("BreakBlock fence failed")
	}
	if got := countDroppedItems(srv, "minecraft:lead"); got < 1 {
		t.Fatalf("expected lead drop when leash fence broken, got %d", got)
	}
	_ = rng
}

func TestPowderSnowBucketAndWaterBottleGuard(t *testing.T) {
	srv, sess, cache := newVanillaBlocksTestServer(t)
	y := world.FlatSurfaceY
	slot := sess.HeldInventorySlot()

	// Place powder_snow from powder_snow_bucket.
	sess.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:powder_snow_bucket", 1))
	if _, handled := srv.UsePowderSnowBucketOnBlock(sess, HandMain, 4, y, 4, 1); !handled {
		t.Fatal("expected powder_snow_bucket to place powder_snow")
	}
	if !world.IsPowderSnowBlock(cache.GetBlock(4, y+1, 4)) {
		t.Fatalf("block at (4,%d,4) = %s, want powder_snow", y+1, world.BlockName(cache.GetBlock(4, y+1, 4)))
	}
	if got := sess.InventorySlot(slot).ResolvedID(); got != "minecraft:bucket" {
		t.Fatalf("slot after placing powder_snow = %q, want minecraft:bucket", got)
	}

	// Pick powder_snow back up with empty bucket.
	if _, handled := srv.UsePowderSnowBucketOnBlock(sess, HandMain, 4, y+1, 4, 1); !handled {
		t.Fatal("expected empty bucket to pick up powder_snow")
	}
	if cache.GetBlock(4, y+1, 4) != world.StateAir {
		t.Fatalf("expected air after picking up powder_snow, got %s", world.BlockName(cache.GetBlock(4, y+1, 4)))
	}
	if got := sess.InventorySlot(slot).ResolvedID(); got != "minecraft:powder_snow_bucket" {
		t.Fatalf("slot after picking up powder_snow = %q, want minecraft:powder_snow_bucket", got)
	}

	// Non-water potion must NOT convert dirt to mud.
	dirtSt, _ := world.DefaultBlockStateID("minecraft:dirt")
	cache.SetBlock(6, y, 6, dirtSt)
	sess.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:potion", 1))
	SetSlotPotionType(sess, slot, "minecraft:healing")
	if handled, _, _ := srv.InteractBlockWithToolOrItem(sess, 6, y, 6, "up", slot, nil); handled {
		t.Fatal("healing potion must not convert dirt to mud")
	}
	if world.BlockName(cache.GetBlock(6, y, 6)) != "minecraft:dirt" {
		t.Fatalf("block changed unexpectedly to %s", world.BlockName(cache.GetBlock(6, y, 6)))
	}

	// Water bottle DOES convert dirt to mud and clears potion type on resulting glass_bottle.
	SetSlotPotionType(sess, slot, PotionWater)
	if handled, act, _ := srv.InteractBlockWithToolOrItem(sess, 6, y, 6, "up", slot, nil); !handled || act != "convert_mud" {
		t.Fatalf("water bottle InteractBlockWithToolOrItem = (%v, %q), want (true, convert_mud)", handled, act)
	}
	if world.BlockName(cache.GetBlock(6, y, 6)) != "minecraft:mud" {
		t.Fatalf("expected minecraft:mud, got %s", world.BlockName(cache.GetBlock(6, y, 6)))
	}
	if sess.InventorySlot(slot).ResolvedID() != "minecraft:glass_bottle" || GetSlotPotionType(sess, slot) != "" {
		t.Fatalf("after mud conversion slot=%+v potion=%q, want glass_bottle with empty potion", sess.InventorySlot(slot), GetSlotPotionType(sess, slot))
	}
}
