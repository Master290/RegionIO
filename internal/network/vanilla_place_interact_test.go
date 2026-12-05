package network

import (
	"io"
	"log/slog"
	"net"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func newVanillaPlaceInteractHarness(t *testing.T) (*handler, *server.Server, *server.PlayerSession, *world.Cache) {
	t.Helper()
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := server.NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	cConn, sConn := net.Pipe()
	go func() {
		_, _ = io.Copy(io.Discard, cConn)
	}()
	t.Cleanup(func() {
		_ = cConn.Close()
		_ = sConn.Close()
	})
	conn := NewConn(sConn)
	sess, err := srv.RegisterPlayer(server.Profile{
		Name: "PlaceInteractTester",
		UUID: server.OfflineUUID("PlaceInteractTester"),
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(sess, server.GameModeSurvival)
	_ = srv.TeleportPlayer(sess, 10.5, float64(world.FlatSurfaceY+1), 10.5, 0, 0)

	h := &handler{
		srv:     srv,
		session: sess,
		conn:    conn,
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for i := range h.hotbar {
		h.hotbar[i] = -1
	}
	return h, srv, sess, cache
}

func sendUseItemOn(t *testing.T, h *handler, hand int32, x, y, z int, face int32, cursorX, cursorY, cursorZ float32, seq int32) {
	t.Helper()
	w := protocol.NewWriter(32)
	w.VarInt(hand)
	w.Position(x, y, z)
	w.VarInt(face)
	w.Float32(cursorX)
	w.Float32(cursorY)
	w.Float32(cursorZ)
	w.Bool(false)
	w.Bool(false)
	w.VarInt(seq)
	pkt := protocol.Packet{ID: protocol.PlayUseItemOn, Data: w.Bytes()}
	if err := h.handleUseItemOn(pkt); err != nil {
		t.Fatalf("handleUseItemOn(%d,%d,%d face=%d): %v", x, y, z, face, err)
	}
}

func setMainHandItem(h *handler, itemID string, count int32) int {
	slot := h.session.HeldInventorySlot()
	st := world.NewNamedItemStack(itemID, count)
	h.session.SetInventorySlot(slot, st)
	if h.heldSlot >= 0 && int(h.heldSlot) < len(h.hotbar) {
		h.hotbar[h.heldSlot] = st.ResolvedItemID()
	}
	return slot
}

func TestHandleUseItemOnApplyBlockWithUpdatesAndNeighbors(t *testing.T) {
	h, srv, sess, cache := newVanillaPlaceInteractHarness(t)
	y := world.FlatSurfaceY
	_ = srv.TeleportPlayer(sess, 0.5, float64(y+1), 0.5, 0, 0)

	// 1. Dry sponge placed next to water absorbs water and turns into wet_sponge.
	cache.SetBlock(3, y+1, 2, world.StateWater)
	cache.SetBlock(4, y+1, 2, world.StateWater)
	setMainHandItem(h, "minecraft:sponge", 4)
	sendUseItemOn(t, h, server.HandMain, 2, y, 2, 1, 0.5, 1.0, 0.5, 1)
	if got := world.BlockName(cache.GetBlock(2, y+1, 2)); got != "minecraft:wet_sponge" {
		t.Fatalf("sponge after placement next to water = %q, want minecraft:wet_sponge", got)
	}
	if cache.GetBlock(3, y+1, 2) != world.StateAir || cache.GetBlock(4, y+1, 2) != world.StateAir {
		t.Fatalf("expected adjacent water to be absorbed by dry sponge")
	}

	// 2. Redstone block placed next to redstone_lamp lights the lamp via ApplyBlockWithUpdates.
	lampSt, _ := world.DefaultBlockStateID("minecraft:redstone_lamp")
	cache.SetBlock(3, y+1, 4, lampSt)
	setMainHandItem(h, "minecraft:redstone_block", 4)
	sendUseItemOn(t, h, server.HandMain, 2, y, 4, 1, 0.5, 1.0, 0.5, 2)
	if world.BlockProperties(cache.GetBlock(3, y+1, 4))["lit"] != "true" {
		t.Fatalf("expected redstone_lamp next to placed redstone_block to light up, props=%v", world.BlockProperties(cache.GetBlock(3, y+1, 4)))
	}

	// 3. Campfire placed on hay_block resolves signal_fire=true.
	haySt, _ := world.DefaultBlockStateID("minecraft:hay_block")
	cache.SetBlock(2, y, 6, haySt)
	setMainHandItem(h, "minecraft:campfire", 2)
	sendUseItemOn(t, h, server.HandMain, 2, y, 6, 1, 0.5, 1.0, 0.5, 3)
	if p := world.BlockProperties(cache.GetBlock(2, y+1, 6)); p["signal_fire"] != "true" {
		t.Fatalf("campfire on hay_block signal_fire=%q, want true", p["signal_fire"])
	}

	// 4. Placing a rail next to an existing rail curves the existing rail (UpdateAdjacentRails).
	_ = srv.TeleportPlayer(sess, 12.5, float64(y+1), 12.5, 0, 0)
	railNS, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "north_south", "waterlogged": "false"})
	cache.SetBlock(10, y+1, 10, railNS)
	cache.SetBlock(11, y+1, 10, railNS)
	setMainHandItem(h, "minecraft:rail", 4)
	sendUseItemOn(t, h, server.HandMain, 10, y, 11, 1, 0.5, 1.0, 0.5, 4)
	if sh := world.BlockProperties(cache.GetBlock(10, y+1, 10))["shape"]; sh != "south_east" {
		t.Fatalf("adjacent rail at (10,%d,10) shape=%q after placing south rail, want south_east", y+1, sh)
	}

	// 5. Water bucket washing away a torch drops the torch item entity.
	torchSt, _ := world.DefaultBlockStateID("minecraft:torch")
	cache.SetBlock(14, y+1, 10, torchSt)
	setMainHandItem(h, "minecraft:water_bucket", 1)
	sendUseItemOn(t, h, server.HandMain, 14, y, 10, 1, 0.5, 1.0, 0.5, 5)
	if cache.GetBlock(14, y+1, 10) != world.StateWater {
		t.Fatalf("expected water at (14,%d,10), got %s", y+1, world.BlockName(cache.GetBlock(14, y+1, 10)))
	}
	foundTorch := false
	for _, e := range srv.Entities().All() {
		if e.TypeName == "minecraft:item" && e.Item.ResolvedID() == "minecraft:torch" {
			foundTorch = true
			break
		}
	}
	if !foundTorch {
		t.Fatal("expected water bucket washing away torch to spawn torch item entity")
	}
}

func TestHandleUseItemOnSpecializedPlacements(t *testing.T) {
	h, srv, sess, cache := newVanillaPlaceInteractHarness(t)
	y := world.FlatSurfaceY
	_ = srv.TeleportPlayer(sess, 10.5, float64(y+1), 10.5, 0, 0)

	// 1. Pointed dripstone (stalagmite on floor).
	setMainHandItem(h, "minecraft:pointed_dripstone", 4)
	sendUseItemOn(t, h, server.HandMain, 8, y, 8, 1, 0.5, 1.0, 0.5, 10)
	if !world.IsPointedDripstoneBlock(cache.GetBlock(8, y+1, 8)) || world.BlockProperties(cache.GetBlock(8, y+1, 8))["vertical_direction"] != "up" {
		t.Fatalf("pointed_dripstone = %s props=%v", world.BlockName(cache.GetBlock(8, y+1, 8)), world.BlockProperties(cache.GetBlock(8, y+1, 8)))
	}

	// 2. Sea pickle place + stack 1 -> 2.
	setMainHandItem(h, "minecraft:sea_pickle", 4)
	sendUseItemOn(t, h, server.HandMain, 9, y, 8, 1, 0.5, 1.0, 0.5, 11)
	if p := world.BlockProperties(cache.GetBlock(9, y+1, 8)); p["pickles"] != "1" {
		t.Fatalf("first sea_pickle pickles=%q, want 1", p["pickles"])
	}
	sendUseItemOn(t, h, server.HandMain, 9, y+1, 8, 1, 0.5, 0.5, 0.5, 12)
	if p := world.BlockProperties(cache.GetBlock(9, y+1, 8)); p["pickles"] != "2" {
		t.Fatalf("stacked sea_pickle pickles=%q, want 2", p["pickles"])
	}

	// 3. Turtle egg place + stack 1 -> 2.
	setMainHandItem(h, "minecraft:turtle_egg", 4)
	sendUseItemOn(t, h, server.HandMain, 10, y, 8, 1, 0.5, 1.0, 0.5, 13)
	if p := world.BlockProperties(cache.GetBlock(10, y+1, 8)); p["eggs"] != "1" {
		t.Fatalf("first turtle_egg eggs=%q, want 1", p["eggs"])
	}
	sendUseItemOn(t, h, server.HandMain, 10, y+1, 8, 1, 0.5, 0.5, 0.5, 14)
	if p := world.BlockProperties(cache.GetBlock(10, y+1, 8)); p["eggs"] != "2" {
		t.Fatalf("stacked turtle_egg eggs=%q, want 2", p["eggs"])
	}

	// 4. Sculk shrieker (player-placed can_summon=false) & calibrated_sculk_sensor facing.
	setMainHandItem(h, "minecraft:sculk_shrieker", 2)
	sendUseItemOn(t, h, server.HandMain, 11, y, 8, 1, 0.5, 1.0, 0.5, 15)
	if p := world.BlockProperties(cache.GetBlock(11, y+1, 8)); p["can_summon"] != "false" {
		t.Fatalf("player-placed sculk_shrieker can_summon=%q, want false", p["can_summon"])
	}

	// 5. Conduit placed in water -> waterlogged=true.
	cache.SetBlock(12, y+1, 8, world.StateWater)
	setMainHandItem(h, "minecraft:conduit", 2)
	sendUseItemOn(t, h, server.HandMain, 12, y, 8, 1, 0.5, 1.0, 0.5, 16)
	if p := world.BlockProperties(cache.GetBlock(12, y+1, 8)); world.BlockName(cache.GetBlock(12, y+1, 8)) != "minecraft:conduit" || p["waterlogged"] != "true" {
		t.Fatalf("conduit in water = %s props=%v, want conduit waterlogged=true", world.BlockName(cache.GetBlock(12, y+1, 8)), p)
	}

	// 6. Copper door placed via PlaceCopperDoorAt (both lower and upper halves).
	setMainHandItem(h, "minecraft:copper_door", 2)
	sendUseItemOn(t, h, server.HandMain, 13, y, 8, 1, 0.5, 1.0, 0.5, 17)
	if !world.IsCopperDoorBlock(cache.GetBlock(13, y+1, 8)) || !world.IsCopperDoorBlock(cache.GetBlock(13, y+2, 8)) {
		t.Fatalf("expected copper_door lower+upper halves, got %s and %s",
			world.BlockName(cache.GetBlock(13, y+1, 8)), world.BlockName(cache.GetBlock(13, y+2, 8)))
	}

	// 7. Beehive placed with serialized honey_level + bees restores via OnBeehivePlaced.
	slot := setMainHandItem(h, "minecraft:beehive", 2)
	server.SetSlotItemMeta(sess, slot, server.ItemMeta{CustomName: "honey_level=3;bees=1,10,2400,0"})
	sendUseItemOn(t, h, server.HandMain, 8, y, 12, 1, 0.5, 1.0, 0.5, 18)
	server.SetSlotItemMeta(sess, slot, server.ItemMeta{})
	if lvl := srv.BeehiveHoneyLevelAt(world.DimensionOverworld, 8, y+1, 12); lvl != 3 {
		t.Fatalf("placed beehive honey_level=%d, want 3", lvl)
	}
	if occ := srv.BeehiveOccupants(world.DimensionOverworld, 8, y+1, 12); len(occ) != 1 {
		t.Fatalf("placed beehive occupants=%d, want 1", len(occ))
	}

	// 8. Note block placed on gold_block resolves instrument=bell via OnNoteBlockPlaced.
	goldSt, _ := world.DefaultBlockStateID("minecraft:gold_block")
	cache.SetBlock(9, y, 12, goldSt)
	setMainHandItem(h, "minecraft:note_block", 2)
	sendUseItemOn(t, h, server.HandMain, 9, y, 12, 1, 0.5, 1.0, 0.5, 19)
	if inst := world.BlockProperties(cache.GetBlock(9, y+1, 12))["instrument"]; inst != "bell" {
		t.Fatalf("note_block on gold_block instrument=%q, want bell", inst)
	}

	// 9. Command block and Jigsaw block initialize their block entities.
	setMainHandItem(h, "minecraft:command_block", 2)
	sendUseItemOn(t, h, server.HandMain, 10, y, 12, 1, 0.5, 1.0, 0.5, 20)
	if !world.IsCommandBlock(cache.GetBlock(10, y+1, 12)) {
		t.Fatalf("expected command_block at (10,%d,12)", y+1)
	}
	if _, ok := cache.CommandBlockEntityAt(10, y+1, 12); !ok {
		t.Fatal("expected CommandBlockEntityData to be initialized on placement")
	}

	setMainHandItem(h, "minecraft:jigsaw", 2)
	sendUseItemOn(t, h, server.HandMain, 11, y, 12, 1, 0.5, 1.0, 0.5, 21)
	if !world.IsJigsawBlock(cache.GetBlock(11, y+1, 12)) {
		t.Fatalf("expected jigsaw at (11,%d,12)", y+1)
	}
	if _, ok := cache.JigsawBlockEntityAt(11, y+1, 12); !ok {
		t.Fatal("expected JigsawBlockEntityData to be initialized on placement")
	}
}

func TestHandleUseItemOnSneakBypassAndInteractions(t *testing.T) {
	h, srv, sess, cache := newVanillaPlaceInteractHarness(t)
	y := world.FlatSurfaceY
	_ = srv.TeleportPlayer(sess, 10.5, float64(y+1), 10.5, 0, 0)

	// 1. Sneak-place bypass fix: sneaking with stone on a lever places stone instead of toggling lever!
	leverSt, _ := world.BlockStateByName("minecraft:lever", map[string]string{"face": "floor", "facing": "north", "powered": "false"})
	cache.SetBlock(10, y+1, 9, leverSt)
	sess.SetSneaking(true)
	setMainHandItem(h, "minecraft:stone", 4)
	sendUseItemOn(t, h, server.HandMain, 10, y+1, 9, 1, 0.5, 1.0, 0.5, 30)
	if world.BlockProperties(cache.GetBlock(10, y+1, 9))["powered"] != "false" {
		t.Fatal("sneak-clicking lever with stone must NOT toggle the lever")
	}
	if world.BlockName(cache.GetBlock(10, y+2, 9)) != "minecraft:stone" {
		t.Fatalf("sneak-clicking lever with stone should place stone above, got %s", world.BlockName(cache.GetBlock(10, y+2, 9)))
	}
	sess.SetSneaking(false)

	// 2. Trapdoor right-click toggles open (when not sneaking with item).
	tdSt, _ := world.BlockStateByName("minecraft:oak_trapdoor", map[string]string{
		"facing": "north", "half": "bottom", "open": "false", "powered": "false", "waterlogged": "false",
	})
	cache.SetBlock(9, y+1, 9, tdSt)
	setMainHandItem(h, "minecraft:stone", 4)
	sendUseItemOn(t, h, server.HandMain, 9, y+1, 9, 1, 0.5, 0.5, 0.5, 31)
	if world.BlockProperties(cache.GetBlock(9, y+1, 9))["open"] != "true" {
		t.Fatalf("right-clicking trapdoor should open it, props=%v", world.BlockProperties(cache.GetBlock(9, y+1, 9)))
	}
	// Sneaking with stone on trapdoor places stone instead of closing trapdoor!
	sess.SetSneaking(true)
	sendUseItemOn(t, h, server.HandMain, 9, y+1, 9, 1, 0.5, 1.0, 0.5, 32)
	if world.BlockProperties(cache.GetBlock(9, y+1, 9))["open"] != "true" || world.BlockName(cache.GetBlock(9, y+2, 9)) != "minecraft:stone" {
		t.Fatalf("sneak-clicking trapdoor with stone failed: td=%v above=%s", world.BlockProperties(cache.GetBlock(9, y+1, 9)), world.BlockName(cache.GetBlock(9, y+2, 9)))
	}
	sess.SetSneaking(false)

	// 3. Trial Vault unlock with Trial Key.
	vaultSt := server.MakeVaultBlockState(server.VaultStateActive, "north", false)
	cache.SetBlock(8, y+1, 9, vaultSt)
	slot := setMainHandItem(h, server.ItemTrialKey, 2)
	sendUseItemOn(t, h, server.HandMain, 8, y+1, 9, 3, 0.5, 0.5, 1.0, 33)
	if vs, _, _, ok := server.ParseVaultBlockState(cache.GetBlock(8, y+1, 9)); !ok || vs != server.VaultStateUnlocking {
		t.Fatalf("vault state after trial_key = (%q, %v), want (unlocking, true)", vs, ok)
	}
	if sess.InventorySlot(slot).Count != 1 {
		t.Fatalf("expected 1 trial_key consumed, remaining=%d", sess.InventorySlot(slot).Count)
	}

	// 4. Beehive harvest with shears & glass bottle.
	hiveFull, _ := world.BlockStateByName("minecraft:beehive", map[string]string{"facing": "north", "honey_level": "5"})
	cache.SetBlock(11, y+1, 9, hiveFull)
	setMainHandItem(h, "minecraft:shears", 1)
	sendUseItemOn(t, h, server.HandMain, 11, y+1, 9, 3, 0.5, 0.5, 1.0, 34)
	if lvl := srv.BeehiveHoneyLevelAt(world.DimensionOverworld, 11, y+1, 9); lvl != 0 {
		t.Fatalf("beehive honey_level after shears = %d, want 0", lvl)
	}

	cache.SetBlock(11, y+1, 9, hiveFull)
	slot = setMainHandItem(h, "minecraft:glass_bottle", 1)
	sendUseItemOn(t, h, server.HandMain, 11, y+1, 9, 3, 0.5, 0.5, 1.0, 35)
	if lvl := srv.BeehiveHoneyLevelAt(world.DimensionOverworld, 11, y+1, 9); lvl != 0 {
		t.Fatalf("beehive honey_level after glass_bottle = %d, want 0", lvl)
	}
	if got := sess.InventorySlot(slot).ResolvedID(); got != "minecraft:honey_bottle" {
		t.Fatalf("slot after bottling beehive = %q, want minecraft:honey_bottle", got)
	}

	// 5. Shovel -> dirt_path & douse campfire; Axe -> strip log; Shears -> carve pumpkin; Water bottle -> mud.
	grassSt, _ := world.DefaultBlockStateID("minecraft:grass_block")
	cache.SetBlock(12, y, 9, grassSt)
	cache.SetBlock(12, y+1, 9, world.StateAir)
	setMainHandItem(h, "minecraft:iron_shovel", 1)
	sendUseItemOn(t, h, server.HandMain, 12, y, 9, 1, 0.5, 1.0, 0.5, 36)
	if got := world.BlockName(cache.GetBlock(12, y, 9)); got != "minecraft:dirt_path" {
		t.Fatalf("shovel on grass_block = %q, want minecraft:dirt_path", got)
	}

	logSt, _ := world.DefaultBlockStateID("minecraft:oak_log")
	cache.SetBlock(12, y+1, 10, logSt)
	setMainHandItem(h, "minecraft:iron_axe", 1)
	sendUseItemOn(t, h, server.HandMain, 12, y+1, 10, 3, 0.5, 0.5, 1.0, 37)
	if got := world.BlockName(cache.GetBlock(12, y+1, 10)); got != "minecraft:stripped_oak_log" {
		t.Fatalf("axe on oak_log = %q, want minecraft:stripped_oak_log", got)
	}

	pumpkinSt, _ := world.DefaultBlockStateID("minecraft:pumpkin")
	cache.SetBlock(12, y+1, 11, pumpkinSt)
	setMainHandItem(h, "minecraft:shears", 1)
	sendUseItemOn(t, h, server.HandMain, 12, y+1, 11, 3, 0.5, 0.5, 1.0, 38)
	if got := world.BlockName(cache.GetBlock(12, y+1, 11)); got != "minecraft:carved_pumpkin" {
		t.Fatalf("shears on pumpkin = %q, want minecraft:carved_pumpkin", got)
	}

	dirtSt, _ := world.DefaultBlockStateID("minecraft:dirt")
	cache.SetBlock(12, y, 12, dirtSt)
	slot = setMainHandItem(h, "minecraft:potion", 1)
	server.SetSlotPotionType(sess, slot, server.PotionWater)
	sendUseItemOn(t, h, server.HandMain, 12, y, 12, 1, 0.5, 1.0, 0.5, 39)
	if got := world.BlockName(cache.GetBlock(12, y, 12)); got != "minecraft:mud" {
		t.Fatalf("water bottle on dirt = %q, want minecraft:mud", got)
	}

	// 6. Spawn egg on spawner configures spawner; spawn egg on stone spawns mob and consumes 1 egg.
	spawnerSt, _ := world.DefaultBlockStateID("minecraft:spawner")
	cache.SetBlock(13, y+1, 10, spawnerSt)
	slot = setMainHandItem(h, "minecraft:zombie_spawn_egg", 3)
	sendUseItemOn(t, h, server.HandMain, 13, y+1, 10, 1, 0.5, 1.0, 0.5, 40)
	if be, ok := srv.EnsureMobSpawnerAt(world.DimensionOverworld, 13, y+1, 10); !ok || be.EntityID != "minecraft:zombie" {
		t.Fatalf("spawner entity after zombie_spawn_egg = (%+v, %v), want minecraft:zombie", be, ok)
	}
	if sess.InventorySlot(slot).Count != 2 {
		t.Fatalf("expected 1 spawn egg consumed on spawner, got %d", sess.InventorySlot(slot).Count)
	}

	sendUseItemOn(t, h, server.HandMain, 13, y, 11, 1, 0.5, 1.0, 0.5, 41)
	if sess.InventorySlot(slot).Count != 1 {
		t.Fatalf("expected 1 spawn egg consumed on mob spawn, got %d", sess.InventorySlot(slot).Count)
	}
	foundZombie := false
	for _, e := range srv.Entities().All() {
		if e.TypeName == "minecraft:zombie" {
			foundZombie = true
			break
		}
	}
	if !foundZombie {
		t.Fatal("expected zombie_spawn_egg on stone to spawn minecraft:zombie")
	}

	// 7. Fish bucket (cod_bucket) spawns cod + powder_snow_bucket placement & pickup.
	slot = setMainHandItem(h, "minecraft:cod_bucket", 1)
	sendUseItemOn(t, h, server.HandMain, 13, y, 12, 1, 0.5, 1.0, 0.5, 42)
	foundCod := false
	for _, e := range srv.Entities().All() {
		if e.TypeName == "minecraft:cod" {
			foundCod = true
			break
		}
	}
	if !foundCod {
		t.Fatal("expected cod_bucket to spawn minecraft:cod")
	}

	slot = setMainHandItem(h, "minecraft:powder_snow_bucket", 1)
	sendUseItemOn(t, h, server.HandMain, 13, y, 13, 1, 0.5, 1.0, 0.5, 43)
	if !world.IsPowderSnowBlock(cache.GetBlock(13, y+1, 13)) || sess.InventorySlot(slot).ResolvedID() != "minecraft:bucket" {
		t.Fatalf("powder_snow_bucket placement failed: blk=%s held=%s", world.BlockName(cache.GetBlock(13, y+1, 13)), sess.InventorySlot(slot).ResolvedID())
	}
	sendUseItemOn(t, h, server.HandMain, 13, y+1, 13, 1, 0.5, 1.0, 0.5, 44)
	if cache.GetBlock(13, y+1, 13) != world.StateAir || sess.InventorySlot(slot).ResolvedID() != "minecraft:powder_snow_bucket" {
		t.Fatalf("powder_snow pickup failed: blk=%s held=%s", world.BlockName(cache.GetBlock(13, y+1, 13)), sess.InventorySlot(slot).ResolvedID())
	}

	// 8. TieLeashedMobsToFence on fence right-click.
	fenceSt, _ := world.DefaultBlockStateID("minecraft:oak_fence")
	cache.SetBlock(11, y+1, 11, fenceSt)
	sheepID, err := srv.SpawnMob(11.5, float64(y+1), 12.0, "minecraft:sheep")
	if err != nil {
		t.Fatalf("SpawnMob sheep: %v", err)
	}
	if !srv.LeashMobToEntity(sheepID, sess.EntityID) {
		t.Fatal("LeashMobToEntity failed")
	}
	h.session.SetInventorySlot(slot, world.ItemStack{})
	h.hotbar[h.heldSlot] = -1
	sendUseItemOn(t, h, server.HandMain, 11, y+1, 11, 1, 0.5, 0.5, 0.5, 45)
	if len(srv.MobsLeashedToHolder(sess.EntityID)) != 0 {
		t.Fatal("expected sheep to be transferred from player to fence leash knot")
	}

	// 9. InteractWithLightBlock cycles light level when holding light item.
	lightSt, _ := world.BlockStateByName("minecraft:light", map[string]string{"level": "15", "waterlogged": "false"})
	cache.SetBlock(10, y+1, 12, lightSt)
	setMainHandItem(h, "minecraft:light", 1)
	sendUseItemOn(t, h, server.HandMain, 10, y+1, 12, 1, 0.5, 0.5, 0.5, 46)
	if lvl := world.BlockProperties(cache.GetBlock(10, y+1, 12))["level"]; lvl != "0" {
		t.Fatalf("light block level after right-click = %q, want 0", lvl)
	}
}
