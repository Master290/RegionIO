package server

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func TestVanillaMechanismsCrossChunkTicketsForceLoadPortalsAndEnderPearls(t *testing.T) {
	worldDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	owCache := srv.DimensionChunks(world.DimensionOverworld)
	netherCache := srv.DimensionChunks(world.DimensionNether)
	endCache := srv.DimensionChunks(world.DimensionEnd)

	// 1. /forceload permanent forced ticket (level 31): loads chunk, persists, reloads cleanly.
	const flCX, flCZ int32 = 42, -19
	if owCache.IsChunkLoaded(flCX, flCZ) {
		t.Fatalf("expected chunk (%d,%d) to start unloaded", flCX, flCZ)
	}
	if !srv.SetChunkForceLoaded(world.DimensionOverworld, flCX, flCZ, true) {
		t.Fatal("SetChunkForceLoaded returned false")
	}
	if !owCache.IsChunkLoaded(flCX, flCZ) {
		t.Fatalf("expected force-loaded chunk (%d,%d) to be actively loaded in DimensionChunks", flCX, flCZ)
	}
	if lvl := srv.EffectiveChunkTicketLevel(world.DimensionOverworld, flCX, flCZ); lvl != TicketLevelForced {
		t.Fatalf("force-loaded ticket level = %d, want %d", lvl, TicketLevelForced)
	}
	if !srv.IsChunkEntityTicking(world.DimensionOverworld, flCX, flCZ) {
		t.Fatal("expected force-loaded chunk to be entity-ticking")
	}

	// Reload into a fresh Server instance sharing WorldDir -> forced chunk reloads & loads into cache.
	srvReload, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(srvReload): %v", err)
	}
	t.Cleanup(func() { srvReload.Close() })
	if !srvReload.IsChunkForceLoaded(world.DimensionOverworld, flCX, flCZ) {
		t.Fatalf("expected chunk (%d,%d) to remain force-loaded after reload", flCX, flCZ)
	}
	if !srvReload.DimensionChunks(world.DimensionOverworld).IsChunkLoaded(flCX, flCZ) {
		t.Fatalf("expected reloaded force-loaded chunk (%d,%d) to be loaded in cache", flCX, flCZ)
	}

	// 2. Nether portal travel automatically adds a level-30, 300-tick, 3x3 portal ticket in destination dimension!
	player, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x46, 1}, Name: "portal_traveler"}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	srv.SetPlayerTransform(player, 800.5, 65.0, -800.5, 0, 0, true)

	resNether, err := srv.TravelThroughNetherPortal(player)
	if err != nil || !resNether.Travelled || resNether.ToDimension != world.DimensionNether {
		t.Fatalf("TravelThroughNetherPortal = (%+v, %v), want travelled to the_nether", resNether, err)
	}
	ncx := int32(int64(math.Floor(resNether.DestX)) >> 4)
	ncz := int32(int64(math.Floor(resNether.DestZ)) >> 4)
	nTickets := srv.ChunkTicketsAt(world.DimensionNether, ncx, ncz)
	foundPortalTicket := false
	for _, tk := range nTickets {
		if tk.Type == TicketTypePortal && tk.Level == TicketLevelPortal && tk.RemainingTicks == TicketPortalTTLTicks {
			foundPortalTicket = true
		}
	}
	if !foundPortalTicket {
		t.Fatalf("expected level-30 300-tick portal ticket at nether (%d,%d), got %+v", ncx, ncz, nTickets)
	}
	// Verify all 9 chunks in the 3x3 radius are actively loaded and entity-ticking (level <= 31)!
	for dz := int32(-1); dz <= 1; dz++ {
		for dx := int32(-1); dx <= 1; dx++ {
			tcx, tcz := ncx+dx, ncz+dz
			if !netherCache.IsChunkLoaded(tcx, tcz) {
				t.Fatalf("expected 3x3 portal chunk (%d,%d) in nether to be actively loaded", tcx, tcz)
			}
			wantLvl := TicketLevelPortal
			if dx != 0 || dz != 0 {
				wantLvl = TicketLevelPortal + 1
			}
			if gotLvl := srv.EffectiveChunkTicketLevel(world.DimensionNether, tcx, tcz); gotLvl != wantLvl {
				t.Fatalf("EffectiveChunkTicketLevel(nether, %d,%d) = %d, want %d", tcx, tcz, gotLvl, wantLvl)
			}
			if !srv.IsChunkEntityTicking(world.DimensionNether, tcx, tcz) {
				t.Fatalf("expected 3x3 portal chunk (%d,%d) to be entity-ticking", tcx, tcz)
			}
		}
	}

	// Entity traveling through a Nether portal also registers a 3x3 portal ticket in destination dimension!
	portalSt, _ := world.BlockStateByName("minecraft:nether_portal", map[string]string{"axis": "x"})
	owCache.SetBlock(1600, 65, 1600, portalSt)
	cowID := srv.entities.Add(&world.Entity{
		TypeName:  "minecraft:cow",
		Dimension: world.DimensionOverworld,
		X:         1600.5,
		Y:         65.0,
		Z:         1600.5,
	})
	entRes, err := srv.CheckEntityPortal(cowID)
	if err != nil || !entRes.Travelled || entRes.ToDimension != world.DimensionNether {
		t.Fatalf("CheckEntityPortal(cow) = (%+v, %v), want travelled to the_nether", entRes, err)
	}
	ecX := int32(int64(math.Floor(entRes.DestX)) >> 4)
	ecZ := int32(int64(math.Floor(entRes.DestZ)) >> 4)
	if lvl := srv.EffectiveChunkTicketLevel(world.DimensionNether, ecX, ecZ); lvl != TicketLevelPortal {
		t.Fatalf("entity portal destination ticket level at (%d,%d) = %d, want %d", ecX, ecZ, lvl, TicketLevelPortal)
	}
	for dz := int32(-1); dz <= 1; dz++ {
		for dx := int32(-1); dx <= 1; dx++ {
			if !netherCache.IsChunkLoaded(ecX+dx, ecZ+dz) {
				t.Fatalf("expected entity portal 3x3 chunk (%d,%d) loaded in nether", ecX+dx, ecZ+dz)
			}
		}
	}

	// 3. End portal travel adds level-30, 300-tick, 3x3 portal ticket in minecraft:the_end!
	resEnd, err := srv.TravelThroughEndPortal(player)
	if err != nil || !resEnd.Travelled || resEnd.ToDimension != world.DimensionEnd {
		t.Fatalf("TravelThroughEndPortal = (%+v, %v), want travelled to the_end", resEnd, err)
	}
	endCX := int32(int64(math.Floor(resEnd.DestX)) >> 4)
	endCZ := int32(int64(math.Floor(resEnd.DestZ)) >> 4)
	if lvl := srv.EffectiveChunkTicketLevel(world.DimensionEnd, endCX, endCZ); lvl != TicketLevelPortal {
		t.Fatalf("End portal ticket level at (%d,%d) = %d, want %d", endCX, endCZ, lvl, TicketLevelPortal)
	}
	for dz := int32(-1); dz <= 1; dz++ {
		for dx := int32(-1); dx <= 1; dx++ {
			if !endCache.IsChunkLoaded(endCX+dx, endCZ+dz) {
				t.Fatalf("expected End portal 3x3 chunk (%d,%d) to be loaded", endCX+dx, endCZ+dz)
			}
		}
	}

	// 4. MC 26.1.2 Ender Pearl chunk loading: pearl thrown across UNLOADED chunks refreshes
	//    level-31 40-tick tickets, loads the target chunk, lands, and teleports the owner!
	srv.ChangePlayerDimension(player, world.DimensionOverworld, 0.5, 66.0, 0.5, 0, 0)
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	healthBeforePearl := player.Snapshot().Health

	// Pick a distant unloaded chunk corridor starting at chunk X=30 (x=480) -> landing around x=520 (chunk 32).
	const startX = 480.5
	const targetChunkX int32 = 32
	if owCache.IsChunkLoaded(targetChunkX, 0) {
		t.Fatalf("expected target pearl chunk (%d,0) to start unloaded", targetChunkX)
	}
	pearlID := srv.SpawnEnderPearlProjectile(player, world.DimensionOverworld, startX, float64(world.FlatSurfaceY)+6.0, 0.5, 1.8, 0.15, 0.0)
	if pearlID == 0 {
		t.Fatal("SpawnEnderPearlProjectile returned 0")
	}
	startTickets := srv.ChunkTicketsAt(world.DimensionOverworld, int32(int(math.Floor(startX))>>4), 0)
	foundPearlTicket := false
	for _, tk := range startTickets {
		if tk.Type == TicketTypeEnderPearl && tk.Level == TicketLevelEnderPearl && tk.RemainingTicks == TicketEnderPearlTTLTicks {
			foundPearlTicket = true
		}
	}
	if !foundPearlTicket {
		t.Fatalf("expected level-31 40-tick ender_pearl ticket at launch chunk, got %+v", startTickets)
	}

	// Step ticks until the pearl flies into the unloaded chunk, loads it, lands, and teleports the owner.
	rng := rand.New(rand.NewSource(46))
	landed := false
	for tick := 0; tick < 80; tick++ {
		srv.StepServerTick(rng)
		if srv.entities.Get(pearlID) == nil {
			landed = true
			break
		}
		// While in flight, verify pearl's current chunk has a refreshed level-31 ender_pearl ticket.
		curEnt := srv.entities.Get(pearlID)
		if curEnt != nil {
			pcx := int32(int64(math.Floor(curEnt.X)) >> 4)
			pcz := int32(int64(math.Floor(curEnt.Z)) >> 4)
			if !owCache.IsChunkLoaded(pcx, pcz) {
				t.Fatalf("expected in-flight pearl chunk (%d,%d) to be actively loaded", pcx, pcz)
			}
			if !srv.IsChunkEntityTicking(world.DimensionOverworld, pcx, pcz) {
				t.Fatalf("expected in-flight pearl chunk (%d,%d) to be entity-ticking", pcx, pcz)
			}
		}
	}
	if !landed {
		t.Fatal("expected in-flight ender pearl to land within 80 ticks")
	}
	snap := player.Snapshot()
	if snap.X < 495.0 {
		t.Fatalf("expected owner to teleport across chunks to pearl landing site (>495), got X=%.2f", snap.X)
	}
	landCX := int32(int64(math.Floor(snap.X)) >> 4)
	landCZ := int32(int64(math.Floor(snap.Z)) >> 4)
	if !owCache.IsChunkLoaded(landCX, landCZ) {
		t.Fatalf("expected pearl landing chunk (%d,%d) to be loaded", landCX, landCZ)
	}
	if snap.Health >= healthBeforePearl {
		t.Fatalf("expected survival ender pearl landing to deal 5.0 fall damage, before=%.1f after=%.1f", healthBeforePearl, snap.Health)
	}
	// After 40 ticks, the ender_pearl ticket expires cleanly while forced chunks stay active.
	for i := 0; i < int(TicketEnderPearlTTLTicks); i++ {
		srv.TickChunkTickets()
	}
	for _, tk := range srv.ChunkTicketsAt(world.DimensionOverworld, landCX, landCZ) {
		if tk.Type == TicketTypeEnderPearl {
			t.Fatalf("expected ender_pearl ticket to expire after %d ticks, still active: %+v", TicketEnderPearlTTLTicks, tk)
		}
	}
	if !srv.IsChunkForceLoaded(world.DimensionOverworld, flCX, flCZ) {
		t.Fatal("expected permanent forced chunk to remain loaded after timed tickets expire")
	}
}

func TestVanillaMechanismsPistonSlimeHoneyGlazedBEAndEntityLaunchCarry(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	dim := world.DimensionOverworld
	srv.BindPistonAndRedstoneHooks(dim)
	y := world.FlatSurfaceY + 2

	stickyEast, _ := world.BlockStateIDByProperties("minecraft:sticky_piston", map[string]string{
		"facing": "east", "extended": "false",
	})
	pistonEast, _ := world.BlockStateIDByProperties("minecraft:piston", map[string]string{
		"facing": "east", "extended": "false",
	})
	stickyUp, _ := world.BlockStateIDByProperties("minecraft:sticky_piston", map[string]string{
		"facing": "up", "extended": "false",
	})
	slime, _ := world.BlockStateIDByProperties("minecraft:slime_block", nil)
	honey, _ := world.BlockStateIDByProperties("minecraft:honey_block", nil)
	glazed, _ := world.BlockStateIDByProperties("minecraft:magenta_glazed_terracotta", map[string]string{"facing": "north"})
	lever, _ := world.BlockStateIDByProperties("minecraft:lever", map[string]string{
		"face": "wall", "facing": "north", "powered": "false",
	})
	redstoneBlock, _ := world.BlockStateIDByProperties("minecraft:redstone_block", nil)

	// 1. Slime does NOT stick to Honey and vice versa (vanilla flying machine rule).
	if world.CanBlocksStickToEachOther(slime, honey) || world.CanBlocksStickToEachOther(honey, slime) {
		t.Fatal("slime_block and honey_block must NEVER stick to each other")
	}
	if !world.CanBlocksStickToEachOther(slime, slime) || !world.CanBlocksStickToEachOther(honey, honey) {
		t.Fatal("slime should stick to slime and honey should stick to honey")
	}

	// Flying-machine independent rails: slime pushes attached stone while adjacent honey stays put.
	cache.ApplyBlockWithUpdates(10, y, 10, stickyEast)
	cache.ApplyBlockWithUpdates(11, y, 10, slime)
	cache.ApplyBlockWithUpdates(11, y, 11, world.StateStone)
	cache.ApplyBlockWithUpdates(11, y, 9, honey)
	cache.ApplyBlockWithUpdates(10, y, 9, lever)
	cache.ToggleLever(10, y, 9)
	cache.StepBlockUpdates(world.PistonTickDelay)
	if cache.GetBlock(12, y, 10) != slime || cache.GetBlock(12, y, 11) != world.StateStone {
		t.Fatal("expected slime + laterally attached stone to advance to x=12")
	}
	if cache.GetBlock(11, y, 9) != honey {
		t.Fatal("expected adjacent honey_block at (11,y,9) NOT to stick to slime_block")
	}

	// 2. Glazed terracotta: pushable in line, never sticks to slime/honey, never pulled by sticky piston.
	cache.ApplyBlockWithUpdates(20, y, 10, stickyEast)
	cache.ApplyBlockWithUpdates(21, y, 10, glazed)
	cache.ApplyBlockWithUpdates(20, y, 9, lever)
	cache.ToggleLever(20, y, 9)
	cache.StepBlockUpdates(world.PistonTickDelay)
	if cache.GetBlock(22, y, 10) != glazed {
		t.Fatalf("expected glazed_terracotta pushed to (22,y,10), got %s", world.BlockName(cache.GetBlock(22, y, 10)))
	}
	cache.ToggleLever(20, y, 9)
	cache.StepBlockUpdates(world.PistonTickDelay)
	if cache.GetBlock(22, y, 10) != glazed || cache.GetBlock(21, y, 10) != world.StateAir {
		t.Fatal("expected glazed_terracotta NOT to be pulled by sticky piston")
	}

	// 3. Java Edition Block Entity rules:
	//    - chest, furnace, hopper, barrel are immovable.
	//    - shulker_box breaks and drops WITH ITS CONTENTS when pushed!
	for i, beName := range []string{"minecraft:chest", "minecraft:furnace", "minecraft:hopper", "minecraft:barrel"} {
		bx := 30 + i*4
		beState, ok := world.BlockStateByName(beName, nil)
		if !ok {
			t.Fatalf("missing block state for %s", beName)
		}
		cache.ApplyBlockWithUpdates(bx, y, 10, pistonEast)
		cache.SetBlock(bx+1, y, 10, beState)
		cache.ApplyBlockWithUpdates(bx, y, 9, lever)
		cache.ToggleLever(bx, y, 9)
		cache.StepBlockUpdates(world.PistonTickDelay)
		if cache.GetBlock(bx+1, y, 10) != beState {
			t.Fatalf("Java BE %s must be immovable by piston", beName)
		}
	}

	shulkerState, ok := world.BlockStateByName("minecraft:blue_shulker_box", map[string]string{"facing": "up"})
	if !ok {
		t.Fatal("missing blue_shulker_box state")
	}
	cache.ApplyBlockWithUpdates(50, y, 10, pistonEast)
	cache.SetBlock(51, y, 10, shulkerState)
	var shSlots [ChestSlotCount]world.ItemStack
	shSlots[0] = world.NewNamedItemStack("minecraft:diamond", 9)
	shSlots[4] = world.NewNamedItemStack("minecraft:emerald", 3)
	srv.SetShulkerBoxSlots(dim, 51, y, 10, shSlots)
	cache.ApplyBlockWithUpdates(50, y, 9, lever)
	cache.ToggleLever(50, y, 9)
	cache.StepBlockUpdates(world.PistonTickDelay)

	if world.BlockName(cache.GetBlock(51, y, 10)) != "minecraft:piston_head" {
		t.Fatalf("expected shulker_box at (51,y,10) to be broken by piston, got %s", world.BlockName(cache.GetBlock(51, y, 10)))
	}
	var shulkerDropID int32
	for _, e := range srv.entities.All() {
		if e.IsItem() && e.Item.ResolvedID() == "minecraft:blue_shulker_box" {
			shulkerDropID = e.ID
			break
		}
	}
	if shulkerDropID == 0 {
		t.Fatal("expected pushed blue_shulker_box to drop a blue_shulker_box item entity")
	}
	dropData, hasData := srv.DroppedShulkerBoxItemData(shulkerDropID)
	if !hasData || dropData == nil {
		t.Fatal("expected dropped blue_shulker_box item entity to preserve its stored contents")
	}
	if dropData.Slots[0].ResolvedID() != "minecraft:diamond" || dropData.Slots[0].Count != 9 ||
		dropData.Slots[4].ResolvedID() != "minecraft:emerald" || dropData.Slots[4].Count != 3 {
		t.Fatalf("dropped shulker box contents mismatch: slot0=%+v slot4=%+v", dropData.Slots[0], dropData.Slots[4])
	}

	// 4. Moving slime_block launches colliding player (+1.0 velocity + PlaySetEntityMotion),
	//    while moving honey_block carries standing player smoothly horizontally with ZERO launch!
	var motionPackets int
	slimePlayer, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x46, 2}, Name: "slime_jumper"}, func(id int32, body []byte) error {
		if id == protocol.PlaySetEntityMotion {
			motionPackets++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer slime_jumper: %v", err)
	}
	srv.SetPlayerTransform(slimePlayer, 70.5, float64(y+2), 10.5, 0, 0, true)

	cache.SetBlock(70, y, 10, stickyUp)
	cache.SetBlock(70, y+1, 10, slime)
	cache.ApplyBlockWithUpdates(70, y-1, 10, redstoneBlock)
	cache.StepBlockUpdates(world.PistonTickDelay)

	sSnap := slimePlayer.Snapshot()
	if sSnap.Y < float64(y+3)-0.05 {
		t.Fatalf("expected upward slime launcher to push player to Y=%d, got %.2f", y+3, sSnap.Y)
	}
	if vel, ok := srv.LastPistonSlimeVelocity(slimePlayer.EntityID); !ok || vel != [3]float64{0, 1, 0} {
		t.Fatalf("player slime launch velocity = (%v, %v), want ([0 1 0], true)", vel, ok)
	}
	if motionPackets == 0 {
		t.Fatal("expected PlaySetEntityMotion packet sent to player launched by slime_block")
	}

	// Honey block horizontal smooth carry (exact 1.0 block, no double-push, no bounce velocity).
	honeyPlayer, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x46, 3}, Name: "honey_rider"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer honey_rider: %v", err)
	}
	// Stand on top of honey_block at vanilla honey height y+0.9375!
	srv.SetPlayerTransform(honeyPlayer, 81.5, float64(y)+0.9375, 10.5, 0, 0, true)
	honeyMobID, err := srv.SpawnArmorStand(dim, 81.5, float64(y+1), 10.5, 0)
	if err != nil {
		t.Fatalf("SpawnArmorStand: %v", err)
	}
	cache.ApplyBlockWithUpdates(80, y, 10, stickyEast)
	cache.ApplyBlockWithUpdates(81, y, 10, honey)
	cache.ApplyBlockWithUpdates(80, y, 9, lever)
	cache.ToggleLever(80, y, 9)
	cache.StepBlockUpdates(world.PistonTickDelay)

	hSnap := honeyPlayer.Snapshot()
	if math.Abs(hSnap.X-82.5) > 0.05 {
		t.Fatalf("expected honey_block to carry player smoothly by +1.0 to X=82.5 (no double-push), got X=%.2f", hSnap.X)
	}
	if _, bounced := srv.LastPistonSlimeVelocity(honeyPlayer.EntityID); bounced {
		t.Fatal("expected honey_block carry NOT to impart slime bounce velocity to player")
	}
	hMob := srv.entities.Get(honeyMobID)
	if hMob == nil || math.Abs(hMob.X-82.5) > 0.05 || hMob.VelocityX != 0 {
		t.Fatalf("expected honey_block to carry entity smoothly to X=82.5 with VelocityX=0, got %+v", hMob)
	}
}

func TestVanillaMechanismsIceBoatSlipperinessAndBubbleColumnPhysics(t *testing.T) {
	srv := newSurvivalTestServer(t)
	cache := srv.Chunks()
	dim := world.DimensionOverworld

	// 1. Exact vanilla friction constants & medium classification for ice, packed_ice, blue_ice, slime_block, land, water.
	iceState, _ := world.BlockStateByName("minecraft:ice", nil)
	packedIceState, _ := world.BlockStateByName("minecraft:packed_ice", nil)
	blueIceState, _ := world.BlockStateByName("minecraft:blue_ice", nil)
	slimeState, _ := world.BlockStateByName("minecraft:slime_block", nil)
	stoneState, _ := world.BlockStateByName("minecraft:stone", nil)

	cache.SetBlock(10, 64, 10, iceState)
	cache.SetBlock(11, 64, 10, packedIceState)
	cache.SetBlock(12, 64, 10, blueIceState)
	cache.SetBlock(13, 64, 10, slimeState)
	cache.SetBlock(14, 64, 10, stoneState)
	cache.SetBlock(15, 64, 10, world.StateWater)

	cases := []struct {
		name     string
		x, y, z  float64
		wantMed  BoatMedium
		wantFric float64
	}{
		{"ice", 10.5, 65.0, 10.5, BoatMediumOnIce, 0.98},
		{"packed_ice", 11.5, 65.0, 10.5, BoatMediumOnIce, 0.98},
		{"blue_ice", 12.5, 65.0, 10.5, BoatMediumOnBlueIce, 0.989},
		{"slime_block", 13.5, 65.0, 10.5, BoatMediumOnSlime, 0.80},
		{"land", 14.5, 65.0, 10.5, BoatMediumOnLand, 0.45},
		{"water", 15.5, 64.9, 10.5, BoatMediumInWater, 0.90},
	}
	for _, tc := range cases {
		med := srv.ClassifyBoatMedium(dim, tc.x, tc.y, tc.z)
		if med != tc.wantMed {
			t.Fatalf("%s: ClassifyBoatMedium = %v, want %v", tc.name, med, tc.wantMed)
		}
		if fric := BoatFrictionForMedium(med); math.Abs(fric-tc.wantFric) > 1e-6 {
			t.Fatalf("%s: BoatFrictionForMedium = %.4f, want %.4f", tc.name, fric, tc.wantFric)
		}
	}

	// 2. Simulate boat terminal speed on packed_ice (~40 m/s) vs blue_ice (~72 m/s)!
	measureBoatMaxSpeedMPS := func(surfaceState uint16, laneZ, trackLen, ticks int) float64 {
		for x := 0; x < trackLen; x++ {
			cache.SetBlock(x, 64, laneZ, surfaceState)
			cache.SetBlock(x, 65, laneZ, world.StateAir)
		}
		driver, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x47, byte(laneZ)}, Name: fmt.Sprintf("ice_racer_%d", laneZ)}, nil)
		if err != nil {
			t.Fatalf("RegisterPlayer: %v", err)
		}
		srv.SetPlayerTransform(driver, 2.5, 65.0, float64(laneZ)+0.5, -90, 0, true)
		boatID, _ := srv.SpawnVehicle(dim, EntityTypeOakBoat, 2.5, 65.0, float64(laneZ)+0.5, -90)
		srv.MountPlayerOnVehicle(driver, boatID)
		_ = srv.HandlePlayerInputPacket(driver, protocol.NewReader(EncodePlayerInputPacket(PlayerInput{Forward: true})))
		var maxSpeed float64
		for i := 0; i < ticks; i++ {
			srv.TickVehicles()
			if ent := srv.entities.Get(boatID); ent != nil {
				spd := math.Hypot(float64(ent.VelocityX)/8000.0, float64(ent.VelocityZ)/8000.0) * 20.0
				if spd > maxSpeed {
					maxSpeed = spd
				}
			}
		}
		srv.RemoveVehicle(boatID)
		return maxSpeed
	}

	packedIceMPS := measureBoatMaxSpeedMPS(packedIceState, 30, 500, 220)
	if packedIceMPS < 38.0 || packedIceMPS > 41.5 {
		t.Fatalf("packed_ice boat max speed = %.2f m/s, want ~40 m/s", packedIceMPS)
	}
	blueIceMPS := measureBoatMaxSpeedMPS(blueIceState, 34, 1100, 340)
	if blueIceMPS < 70.0 || blueIceMPS > 74.0 {
		t.Fatalf("blue_ice boat max speed = %.2f m/s, want ~72.7 m/s", blueIceMPS)
	}

	// 3. Bubble column shake + sink/eject on magma whirlpool (drag=true) AND shake + eject on soul-sand column (drag=false).
	whirlpoolState, _ := world.BlockStateByName("minecraft:bubble_column", map[string]string{"drag": "true"})
	upBubbleState, _ := world.BlockStateByName("minecraft:bubble_column", map[string]string{"drag": "false"})

	for y := 60; y <= 64; y++ {
		cache.SetBlock(50, y, 50, whirlpoolState)
		cache.SetBlock(54, y, 50, upBubbleState)
	}
	cache.SetBlock(50, 65, 50, world.StateAir)
	cache.SetBlock(54, 65, 50, world.StateAir)

	pMagma, _ := srv.RegisterPlayer(Profile{UUID: [16]byte{0x47, 10}, Name: "magma_boater"}, nil)
	pSoul, _ := srv.RegisterPlayer(Profile{UUID: [16]byte{0x47, 11}, Name: "soul_boater"}, nil)
	srv.SetPlayerTransform(pMagma, 50.5, 64.9, 50.5, 0, 0, false)
	srv.SetPlayerTransform(pSoul, 54.5, 64.9, 50.5, 0, 0, false)

	magmaBoat, _ := srv.SpawnVehicle(dim, EntityTypeOakBoat, 50.5, 64.9, 50.5, 0)
	soulBoat, _ := srv.SpawnVehicle(dim, EntityTypeOakBoat, 54.5, 64.9, 50.5, 0)
	srv.MountPlayerOnVehicle(pMagma, magmaBoat)
	srv.MountPlayerOnVehicle(pSoul, soulBoat)

	startMagmaY := srv.entities.Get(magmaBoat).Y
	for tick := 0; tick < 62; tick++ {
		srv.TickVehicles()
	}
	if st, ok := srv.VehicleStateByID(magmaBoat); !ok || st.BubbleTime < 60 {
		t.Fatalf("expected magma boat BubbleTime >= 60, got %+v", st)
	}
	if srv.PlayerMountedVehicle(pMagma) != 0 {
		t.Fatal("expected magma whirlpool to eject boat passenger after 60 ticks")
	}
	if endY := srv.entities.Get(magmaBoat).Y; endY >= startMagmaY-0.2 {
		t.Fatalf("expected magma whirlpool boat to sink below %.2f, got %.2f", startMagmaY, endY)
	}
	if srv.PlayerMountedVehicle(pSoul) != 0 {
		t.Fatal("expected soul-sand bubble column to eject boat passenger after 60 ticks")
	}
}

func TestVanillaMechanismsFurnaceHopperAndTNTMinecartFullFidelity(t *testing.T) {
	srv := newSurvivalTestServer(t)
	cache := srv.Chunks()
	dim := world.DimensionOverworld

	stoneState, _ := world.BlockStateByName("minecraft:stone", nil)
	ewRail, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "east_west", "waterlogged": "false"})
	nsRail, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "north_south", "waterlogged": "false"})
	swRail, _ := world.BlockStateByName("minecraft:rail", map[string]string{"shape": "south_west", "waterlogged": "false"})
	actOn, _ := world.BlockStateByName("minecraft:activator_rail", map[string]string{"shape": "east_west", "powered": "true", "waterlogged": "false"})
	actOff, _ := world.BlockStateByName("minecraft:activator_rail", map[string]string{"shape": "east_west", "powered": "false", "waterlogged": "false"})

	// --- 1. Furnace Minecart: coal/charcoal fuel (3600, max 32000), push away from player, smoke particles, curved rail, push linked carts ---
	for x := 10; x <= 20; x++ {
		cache.SetBlock(x, 64, 10, stoneState)
		cache.SetBlock(x, 65, 10, ewRail)
	}
	// Curve south at X=20 -> Z=11..15.
	cache.SetBlock(20, 65, 10, swRail)
	for z := 11; z <= 15; z++ {
		cache.SetBlock(20, 64, z, stoneState)
		cache.SetBlock(20, 65, z, nsRail)
	}

	var smokeCount int
	player, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x48, 1}, Name: "cart_engineer"}, func(id int32, body []byte) error {
		if id == PlayLevelParticlesCB {
			smokeCount++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	// Stand WEST of the furnace cart (x=11.0), facing NORTH (yaw=180): push direction must still be AWAY from player (+X)!
	srv.SetPlayerTransform(player, 11.0, 65.0, 10.5, 180, 0, true)

	furnaceCartID, _ := srv.SpawnVehicle(dim, EntityTypeFurnaceMinecart, 12.5, 65.0625, 10.5, 0)
	linkedCart1, _ := srv.SpawnVehicle(dim, EntityTypeChestMinecart, 13.5, 65.0625, 10.5, 0)
	linkedCart2, _ := srv.SpawnVehicle(dim, EntityTypeMinecart, 14.5, 65.0625, 10.5, 0)

	player.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:coal", 10))
	player.SetSelectedSlot(0)
	if !srv.RefuelFurnaceMinecart(player, furnaceCartID) {
		t.Fatal("RefuelFurnaceMinecart with coal failed")
	}
	// Also test charcoal + 32000 cap.
	player.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:charcoal", 10))
	for i := 0; i < 9; i++ {
		if !srv.RefuelFurnaceMinecart(player, furnaceCartID) {
			t.Fatalf("RefuelFurnaceMinecart with charcoal #%d failed", i)
		}
	}
	fState, ok := srv.VehicleStateByID(furnaceCartID)
	if !ok || fState.Fuel != FurnaceMinecartMaxFuel {
		t.Fatalf("furnace fuel after 10x coal/charcoal = %d, want capped at %d", fState.Fuel, FurnaceMinecartMaxFuel)
	}
	if fState.PushX <= 0.9 || math.Abs(fState.PushZ) > 0.1 {
		t.Fatalf("expected furnace push direction away from player (+X), got (%.2f, %.2f)", fState.PushX, fState.PushZ)
	}

	c1StartX := srv.entities.Get(linkedCart1).X
	c2StartX := srv.entities.Get(linkedCart2).X
	for tick := 0; tick < 16; tick++ {
		srv.TickVehicles()
	}
	if smokeCount == 0 {
		t.Fatal("expected fueled furnace_minecart to emit smoke particles (PlayLevelParticlesCB)")
	}
	if got := srv.entities.Get(linkedCart1).X; got <= c1StartX+0.5 {
		t.Fatalf("expected furnace_minecart to push linked cart #1 ahead: start=%.2f now=%.2f", c1StartX, got)
	}
	if got := srv.entities.Get(linkedCart2).X; got <= c2StartX+0.5 {
		t.Fatalf("expected furnace_minecart to push linked cart #2 ahead: start=%.2f now=%.2f", c2StartX, got)
	}

	// Clean up furnace train before next subtest.
	srv.RemoveVehicle(furnaceCartID)
	srv.RemoveVehicle(linkedCart1)
	srv.RemoveVehicle(linkedCart2)

	// --- 2. Hopper Minecart: expanded suction box (+/-1.0 XZ, through 1-block solid block), 5 containers above, powered/unpowered activator rail ---
	for x := 30; x <= 42; x++ {
		cache.SetBlock(x, 64, 30, stoneState)
		cache.SetBlock(x, 65, 30, ewRail)
		cache.SetBlock(x, 66, 30, world.StateAir)
		cache.SetBlock(x, 67, 30, world.StateAir)
	}

	// 2a. Expanded suction (+/-1.0 X/Z) AND through a 1-block solid stone block above rail (y=66, item at y=67.0).
	cache.SetBlock(31, 66, 30, stoneState)
	hopperCartID, _ := srv.SpawnVehicle(dim, EntityTypeHopperMinecart, 31.5, 65.0625, 30.5, 0)
	srv.SpawnItemEntityInDimension(dim, 31.5+0.95, 65.2, 30.5, world.NewNamedItemStack("minecraft:iron_ingot", 2))
	srv.SpawnItemEntityInDimension(dim, 31.5, 67.0, 30.5, world.NewNamedItemStack("minecraft:diamond", 1))
	srv.TickVehicles()
	var gotIron, gotDiamond int
	for i := 0; i < HopperMinecartSlotCount; i++ {
		st := srv.VehicleContainerSlot(hopperCartID, i)
		switch st.ResolvedID() {
		case "minecraft:iron_ingot":
			gotIron += int(st.Count)
		case "minecraft:diamond":
			gotDiamond += int(st.Count)
		}
	}
	if gotIron != 2 {
		t.Fatalf("expected hopper_minecart to pull item at +0.95 X (within +/-1.0), got iron=%d", gotIron)
	}
	if gotDiamond != 1 {
		t.Fatalf("expected hopper_minecart to pull dropped item through 1-block solid stone block above, got diamond=%d", gotDiamond)
	}
	srv.RemoveVehicle(hopperCartID)

	// 2b. Pull from all 5 container types directly above (chest, barrel, furnace, shulker_box, hopper).
	chestSt, _ := world.BlockStateByName("minecraft:chest", map[string]string{"facing": "north", "type": "single", "waterlogged": "false"})
	barrelSt, _ := world.BlockStateByName("minecraft:barrel", map[string]string{"facing": "up", "open": "false"})
	furnaceSt, _ := world.BlockStateByName("minecraft:furnace", map[string]string{"facing": "north", "lit": "false"})
	shulkerSt, _ := world.BlockStateByName("minecraft:shulker_box", map[string]string{"facing": "up"})
	hopperBlkSt, _ := world.BlockStateByName("minecraft:hopper", map[string]string{"facing": "down", "enabled": "true"})

	cache.SetBlock(33, 66, 30, chestSt)
	srv.SetChestSlotInDim(dim, 33, 66, 30, 0, world.NewNamedItemStack("minecraft:apple", 2))

	cache.SetBlock(34, 66, 30, barrelSt)
	srv.SetChestSlotInDim(dim, 34, 66, 30, 0, world.NewNamedItemStack("minecraft:bread", 2))

	cache.SetBlock(35, 66, 30, furnaceSt)
	srv.SetFurnaceSlotInDim(dim, 35, 66, 30, 2, world.NewNamedItemStack("minecraft:cooked_beef", 2))

	cache.SetBlock(36, 66, 30, shulkerSt)
	var shCont [ChestSlotCount]world.ItemStack
	shCont[0] = world.NewNamedItemStack("minecraft:emerald", 2)
	srv.SetShulkerBoxSlots(dim, 36, 66, 30, shCont)

	cache.SetBlock(37, 66, 30, hopperBlkSt)
	srv.SetHopperSlotInDimension(dim, 37, 66, 30, 0, world.NewNamedItemStack("minecraft:gold_ingot", 2))

	containerTests := []struct {
		x      int
		wantID string
	}{
		{33, "minecraft:apple"},
		{34, "minecraft:bread"},
		{35, "minecraft:cooked_beef"},
		{36, "minecraft:emerald"},
		{37, "minecraft:gold_ingot"},
	}
	for _, ct := range containerTests {
		cid, _ := srv.SpawnVehicle(dim, EntityTypeHopperMinecart, float64(ct.x)+0.5, 65.0625, 30.5, 0)
		srv.TickVehicles()
		if got := srv.VehicleContainerSlot(cid, 0); got.ResolvedID() != ct.wantID || got.Count < 1 {
			t.Fatalf("hopper_minecart under container at x=%d pulled %+v, want >=1x %s", ct.x, got, ct.wantID)
		}
		srv.RemoveVehicle(cid)
	}

	// 2c. Powered activator_rail disables hopper_minecart immediately; unpowered activator_rail re-enables it!
	cache.SetBlock(39, 65, 30, actOn)
	cache.SetBlock(40, 65, 30, actOn)
	cache.SetBlock(42, 65, 30, actOff)
	hActID, _ := srv.SpawnVehicle(dim, EntityTypeHopperMinecart, 38.8, 65.0625, 30.5, 0)
	srv.entities.Update(hActID, func(e *world.Entity) { e.VelocityX = int16(0.4 * 8000) })
	// Place stick at x=40.5 so cart must pass over powered activator_rail at x=39 BEFORE coming within suction range!
	srv.SpawnItemEntityInDimension(dim, 40.5, 65.2, 30.5, world.NewNamedItemStack("minecraft:stick", 1))
	for i := 0; i < 4; i++ {
		srv.TickVehicles()
	}
	if srv.IsHopperMinecartEnabled(hActID) {
		t.Fatal("expected powered activator_rail to disable hopper_minecart")
	}
	if !srv.VehicleContainerSlot(hActID, 0).IsEmpty() {
		t.Fatalf("expected disabled hopper_minecart on powered activator_rail NOT to suck items, got %+v", srv.VehicleContainerSlot(hActID, 0))
	}
	// Move onto unpowered activator_rail at x=42 -> re-enabled and sucks feather there!
	srv.entities.Update(hActID, func(e *world.Entity) { e.X = 42.5; e.VelocityX = 0 })
	srv.SpawnItemEntityInDimension(dim, 42.5, 65.2, 30.5, world.NewNamedItemStack("minecraft:feather", 1))
	srv.TickVehicles()
	if !srv.IsHopperMinecartEnabled(hActID) {
		t.Fatal("expected unpowered activator_rail to re-enable hopper_minecart")
	}
	if got := srv.VehicleContainerSlot(hActID, 0); got.ResolvedID() != "minecraft:feather" {
		t.Fatalf("expected re-enabled hopper_minecart to suck feather, got %+v", got)
	}
	srv.RemoveVehicle(hActID)

	// --- 3. TNT Minecart: speed-scaled blast radius, powered activator rail (80t), fall > 3 blocks, high-speed derail, fire/lava, flame arrow ---
	// 3a. Exact speed-scaled blast radius formula: 4.0 + min(speed, 5.0) * 1.5
	if got := TNTMinecartExplosionRadiusForSpeed(0.0); math.Abs(got-4.0) > 1e-6 {
		t.Fatalf("radius(0) = %.2f, want 4.0", got)
	}
	if got := TNTMinecartExplosionRadiusForSpeed(2.0); math.Abs(got-7.0) > 1e-6 {
		t.Fatalf("radius(2) = %.2f, want 7.0", got)
	}
	if got := TNTMinecartExplosionRadiusForSpeed(8.0); math.Abs(got-11.5) > 1e-6 {
		t.Fatalf("radius(8) = %.2f, want 11.5 (clamped at speed=5.0)", got)
	}

	// 3b. Powered activator_rail ignites 80-tick fuse.
	cache.SetBlock(60, 64, 60, stoneState)
	cache.SetBlock(60, 65, 60, actOn)
	tntActID, _ := srv.SpawnVehicle(dim, EntityTypeTNTMinecart, 60.5, 65.0625, 60.5, 0)
	if st, ok := srv.VehicleStateByID(tntActID); !ok || st.FuseTicks != 80 {
		t.Fatalf("TNT minecart on powered activator_rail FuseTicks = %d, want 80", st.FuseTicks)
	}
	srv.RemoveVehicle(tntActID)

	// 3c. Fall > 3 blocks detonates immediately on impact via DetonateExplosion!
	dirtState, _ := world.BlockStateByName("minecraft:dirt", nil)
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			cache.SetBlock(70+dx, 64, 70+dz, dirtState)
			for y := 65; y <= 75; y++ {
				cache.SetBlock(70+dx, y, 70+dz, world.StateAir)
			}
		}
	}
	tntFallID, _ := srv.SpawnVehicle(dim, EntityTypeTNTMinecart, 70.5, 71.0, 70.5, 0)
	detonatedOnFall := false
	for tick := 0; tick < 30; tick++ {
		srv.TickVehicles()
		if srv.entities.Get(tntFallID) == nil {
			detonatedOnFall = true
			break
		}
	}
	if !detonatedOnFall {
		t.Fatal("expected TNT minecart falling > 3 blocks (6 blocks) to detonate immediately on landing")
	}
	if cache.GetBlock(70, 64, 70) != world.StateAir {
		t.Fatal("expected TNT minecart fall detonation via DetonateExplosion to crater the dirt floor below")
	}

	// 3d. High-speed derail off rail detonates immediately!
	cache.SetBlock(80, 64, 80, stoneState)
	cache.SetBlock(80, 65, 80, ewRail)
	cache.SetBlock(81, 64, 80, dirtState)
	cache.SetBlock(81, 65, 80, world.StateAir)
	tntDerailID, _ := srv.SpawnVehicle(dim, EntityTypeTNTMinecart, 80.8, 65.0625, 80.5, 0)
	srv.entities.Update(tntDerailID, func(e *world.Entity) { e.VelocityX = int16(0.4 * 8000) })
	srv.TickVehicles()
	if srv.entities.Get(tntDerailID) != nil {
		t.Fatal("expected high-speed TNT minecart derailment to detonate immediately")
	}

	// 3e. Fire / lava contact ignites 80-tick fuse.
	fireState, _ := world.BlockStateByName("minecraft:fire", nil)
	cache.SetBlock(90, 64, 90, stoneState)
	cache.SetBlock(90, 65, 90, fireState)
	tntFireID, _ := srv.SpawnVehicle(dim, EntityTypeTNTMinecart, 90.5, 65.0, 90.5, 0)
	srv.TickVehicles()
	if st, ok := srv.VehicleStateByID(tntFireID); !ok || st.FuseTicks != TNTMinecartDefaultFuseTicks {
		t.Fatalf("expected fire contact to ignite 80-tick TNT minecart fuse, got %+v", st)
	}
	srv.RemoveVehicle(tntFireID)

	// 3f. Flame arrow (burning arrow colliding in tick OR IgniteTNTMinecartByProjectile) detonates immediately!
	cache.SetBlock(100, 64, 100, dirtState)
	cache.SetBlock(100, 65, 100, ewRail)
	tntArrowID, _ := srv.SpawnVehicle(dim, EntityTypeTNTMinecart, 100.5, 65.0625, 100.5, 0)
	arrowID := srv.entities.Add(&world.Entity{
		TypeName:  "minecraft:arrow",
		Dimension: dim,
		X:         100.5,
		Y:         65.2,
		Z:         100.5,
	})
	srv.SetEntityFireTicks(arrowID, 100)
	srv.TickVehicles()
	if srv.entities.Get(tntArrowID) != nil {
		t.Fatal("expected burning arrow collision to detonate TNT minecart immediately")
	}

	// Also verify direct IgniteTNTMinecartByProjectile helper (unlit arrow ignored; flame arrow detonates).
	tntArrowID2, _ := srv.SpawnVehicle(dim, EntityTypeTNTMinecart, 105.5, 65.0625, 100.5, 0)
	if srv.IgniteTNTMinecartByProjectile(tntArrowID2, "minecraft:arrow", false) {
		t.Fatal("expected non-burning arrow NOT to detonate TNT minecart")
	}
	if !srv.IgniteTNTMinecartByProjectile(tntArrowID2, "minecraft:arrow", true) || srv.entities.Get(tntArrowID2) != nil {
		t.Fatal("expected burning arrow via IgniteTNTMinecartByProjectile to detonate TNT minecart")
	}
}
