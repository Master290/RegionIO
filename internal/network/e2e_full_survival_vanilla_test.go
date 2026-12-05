package network

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/server"
	"regionio/internal/world"
)

func assertNoTmpFilesInTree(t *testing.T, root string) {
	t.Helper()
	if err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, ".tmp") || strings.Contains(name, ".tmp.") {
			t.Errorf("leftover temp file found in %s: %s", root, p)
		}
		return nil
	}); err != nil {
		t.Fatalf("WalkDir(%s): %v", root, err)
	}
}

func readAnvilChunkRootNBT(t *testing.T, dir string, cx, cz int32) *nbt.Compound {
	t.Helper()
	rx := int(cx >> 5)
	rz := int(cz >> 5)
	lx := int(cx) - rx*32
	lz := int(cz) - rz*32

	rf, err := world.OpenRegion(dir, rx, rz)
	if err != nil {
		t.Fatalf("OpenRegion(%s, %d, %d): %v", dir, rx, rz, err)
	}
	defer func() { _ = rf.Close() }()

	raw, err := rf.ReadChunk(lx, lz)
	if err != nil {
		t.Fatalf("ReadChunk(%s, %d, %d): %v", dir, cx, cz, err)
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		t.Fatalf("UnmarshalNamed(%s, %d, %d): %v", dir, cx, cz, err)
	}
	root, ok := tag.(*nbt.Compound)
	if !ok || root == nil {
		t.Fatalf("invalid root NBT compound in %s (%d, %d)", dir, cx, cz)
	}
	return root
}

func sendAttackEntity2612(t *testing.T, conn *Conn, entityID int32) {
	t.Helper()
	if err := conn.Send(server.PlayAttackSB, server.EncodeAttackPacket(entityID)); err != nil {
		t.Fatalf("send PlayAttackSB(%d): %v", entityID, err)
	}
}

func sendInteractEntity2612(t *testing.T, conn *Conn, entityID int32, hand int32, sneaking bool) {
	t.Helper()
	if err := conn.Send(server.PlayInteractSB, server.EncodeInteractPacket2612(entityID, hand, 0, 0, 0, sneaking)); err != nil {
		t.Fatalf("send PlayInteractSB(%d): %v", entityID, err)
	}
}

func totalOverworldXPOrbs(srv *server.Server) int32 {
	var total int32
	for _, ent := range srv.Entities().AppendAll(nil) {
		if ent.IsExperienceOrb() && ent.EffectiveDimension() == world.DimensionOverworld {
			cnt := srv.ExperienceOrbCount(ent.ID)
			if cnt < 1 {
				cnt = 1
			}
			total += srv.ExperienceOrbValue(ent.ID) * cnt
		}
	}
	return total
}

func clearOverworldXPOrbs(srv *server.Server) {
	for _, ent := range srv.Entities().AppendAll(nil) {
		if ent.IsExperienceOrb() && ent.EffectiveDimension() == world.DimensionOverworld {
			srv.Entities().Remove(ent.ID)
		}
	}
}

// TestE2EFullVanillaSurvivalLifecycle2612 drives a real TCP protocol 775
// (Minecraft 26.1.2) client and observer against a live network.Listener +
// persistent disk worldDir through the complete vanilla survival lifecycle:
//  1. Join & Initial Sync (Handshake -> Login -> Config -> Play, weather,
//     gamerules, ticking state, attributes, chunk batches, Creative->Survival)
//  2. Wood -> Crafting Table -> Furnace & Smelting (oak log break with observer
//     cracks + drop + pickup, crafting planks/crafting_table/furnace, placing
//     blocks, smelting raw iron with progress & output)
//  3. Combat, Enchantments, & Hurt I-Frames (Sharpness/Looting/Fire Aspect on
//     hostile & passive mobs, 1x XP orbs, cooked beef drop, campfire i-frames)
//  4. Tamed/Named Pet & Workstation POI (tame & name Wolf "Rex" over TCP,
//     place lectern/bed/portal POIs)
//  5. Nether & End Dimension Flow (Nether portal 8:1 + PlayRespawn +
//     LevelEvent(1032) + Nether furnace smelting, End portal arrival + End
//     Crystal placement & attack destruction)
//  6. Live Reconfiguration & 26.1.2 Commands (/version, /waypoint, /dialog,
//     and /reload Play -> Configuration -> Play preserving EntityID & inventory)
//  7. Full SaveAll -> Clean Shutdown -> Fresh Server Restart from Disk (verify
//     player inventory/XP/health/pos, furnace contents, blocks, Wolf "Rex" via
//     Anvil entities/r.0.0.mca, POIs via poi/r.0.0.mca with DataVersion=4790,
//     and zero leftover .tmp files).
func TestE2EFullVanillaSurvivalLifecycle2612(t *testing.T) {
	_ = server.DefaultRecipeBook()
	worldDir := t.TempDir()
	const worldSeed int64 = 2612460
	const heroName = "Steve2612"
	const observerName = "AlexObs"
	const viewDist = 2
	const wantChunks = (2*viewDist + 1) * (2*viewDist + 1) // 25
	surfaceY := world.FlatSurfaceY + 1
	wantHashedSeed := vanillaObfuscateSeed(worldSeed)

	startServer := func(t *testing.T) (*server.Server, string, func()) {
		t.Helper()
		store, err := world.NewStoreForSeed(worldDir, worldSeed)
		if err != nil {
			t.Fatalf("NewStoreForSeed: %v", err)
		}
		cache := world.NewCacheWithLimit(256, world.GenerateFlat, store, 0)
		cache.SetPersistGenerated(true)
		port := freeLocalPort(t)
		cfg := server.DefaultConfig()
		cfg.Host = "127.0.0.1"
		cfg.Port = port
		cfg.WorldDir = worldDir
		cfg.WorldSeed = worldSeed
		cfg.MaxPlayers = 20
		cfg.MaxViewDistance = 8
		cfg.CompressionThreshold = 256

		srv, err := server.NewWithCacheAndStore(cfg, cache, store)
		if err != nil {
			_ = store.Close()
			t.Fatalf("NewWithCacheAndStore: %v", err)
		}
		srv.SetDifficulty(server.DifficultyNormal)
		srv.SetSimulationDistance(6)

		ctx, cancel := context.WithCancel(context.Background())
		listener := NewListener(srv, slog.New(slog.NewTextHandler(io.Discard, nil)))
		done := make(chan error, 1)
		go func() {
			done <- listener.ListenAndServe(ctx)
		}()

		addr := net.JoinHostPort(cfg.Host, itoaPort(port))
		shutdown := func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("listener did not shut down within 5s")
			}
			_ = srv.RequestStop()
			if v, ok := activeServerTickLoops.Load(srv); ok {
				if loopDone, ok := v.(chan struct{}); ok {
					select {
					case <-loopDone:
					case <-time.After(30 * time.Second):
						t.Fatalf("serverTickLoop did not stop within 30s")
					}
				}
			}
			if err := srv.SaveAll(); err != nil {
				t.Fatalf("srv.SaveAll: %v", err)
			}
			srv.Close()
			if err := store.Close(); err != nil {
				t.Fatalf("store.Close: %v", err)
			}
		}
		return srv, addr, shutdown
	}

	srv1, addr1, shutdown1 := startServer(t)
	var shutdown1Once sync.Once
	defer shutdown1Once.Do(shutdown1)

	// Enable rain before initial join so weather sync packets are emitted on Play join.
	srv1.SetWeather(server.WeatherRain, 6000)

	// =========================================================================
	// PHASE 1: Join & Initial Sync (Real TCP Protocol 775)
	// =========================================================================
	heroConn := dialServerWithRetry(t, addr1)
	defer func() { _ = heroConn.Close() }()
	runE2ELoginAndConfiguration(t, heroConn, heroName, viewDist)
	heroJoinPkts, heroBatches, _, heroOutside := collectPlayJoinAndChunks(t, heroConn, wantChunks)
	_ = heroConn.raw.SetDeadline(time.Time{})
	_ = heroConn.Send(protocol.PlayPlayerLoaded, nil)

	if len(heroJoinPkts) == 0 || heroJoinPkts[0].ID != protocol.PlayLogin {
		t.Fatalf("expected PlayLogin as first Play packet, got %v", len(heroJoinPkts))
	}
	login1 := decodePlayLoginPacket(t, heroJoinPkts[0].Body())
	if login1.EntityID <= 0 || login1.DimensionKey != world.DimensionOverworld || login1.HashedSeed != wantHashedSeed {
		t.Fatalf("unexpected initial PlayLogin: %+v", login1)
	}
	if heroBatches == 0 || heroOutside != 0 {
		t.Fatalf("initial chunk batching invalid: batches=%d outside=%d", heroBatches, heroOutside)
	}

	var sawBeginRain, sawRainLevel, sawGameRules, sawTickingState, sawAttributes bool
	for _, p := range heroJoinPkts {
		switch p.ID {
		case protocol.PlayGameEvent:
			r := p.Body()
			ev, err1 := r.ReadByte()
			val, err2 := r.Float32()
			if err1 == nil && err2 == nil {
				if ev == server.GameEventBeginRaining {
					sawBeginRain = true
				}
				if ev == server.GameEventRainLevelChange && val >= 0.99 {
					sawRainLevel = true
				}
			}
		case protocol.PlayGameRuleValues:
			rules, err := server.DecodeGameRuleValuesPacket(p.Body())
			if err != nil {
				t.Fatalf("DecodeGameRuleValuesPacket: %v", err)
			}
			if len(rules) > 0 {
				sawGameRules = true
			}
		case protocol.PlayTickingState:
			r := p.Body()
			rate, err1 := r.Float32()
			frozen, err2 := r.Bool()
			if err1 != nil || err2 != nil {
				t.Fatalf("decode PlayTickingState: err1=%v err2=%v", err1, err2)
			}
			if math.Abs(float64(rate-20.0)) > 0.01 || frozen {
				t.Fatalf("unexpected PlayTickingState: rate=%v frozen=%v, want 20.0/false", rate, frozen)
			}
			sawTickingState = true
		case protocol.PlayUpdateAttributes:
			if eid, err := p.Body().VarInt(); err == nil && eid == login1.EntityID {
				sawAttributes = true
			}
		}
	}
	if !sawBeginRain || !sawRainLevel || !sawGameRules || !sawTickingState || !sawAttributes {
		t.Fatalf("initial join sync missing required packets: beginRain=%v rainLevel=%v gameRules=%v tickingState=%v attributes=%v",
			sawBeginRain, sawRainLevel, sawGameRules, sawTickingState, sawAttributes)
	}

	// Clear rain so campfires/fire aren't extinguished by rain in Phase 3.
	srv1.SetWeather(server.WeatherClear, 6000)

	// Connect observer client.
	obsConn := dialServerWithRetry(t, addr1)
	defer func() { _ = obsConn.Close() }()
	runE2ELoginAndConfiguration(t, obsConn, observerName, viewDist)
	obsJoinPkts, _, _, _ := collectPlayJoinAndChunks(t, obsConn, wantChunks)
	_ = obsConn.raw.SetDeadline(time.Time{})
	_ = obsConn.Send(protocol.PlayPlayerLoaded, nil)

	heroSess := findOnlineSession(t, srv1, heroName)
	obsSess := findOnlineSession(t, srv1, observerName)
	if err := srv1.GrantOp(heroSess.Profile); err != nil {
		t.Fatalf("GrantOp: %v", err)
	}

	// Switch Hero from Creative -> Survival via TCP /gamemode survival.
	sendDigChatCommand(t, heroConn, "gamemode survival")
	waitForCondition(t, 2*time.Second, "Hero switches to Survival", func() bool {
		return heroSess.Snapshot().GameMode == server.GameModeSurvival
	})
	_ = srv1.SetPlayerGameMode(obsSess, server.GameModeSurvival)

	// Position Hero and Observer near each other in chunk (0, 0).
	srv1.SetPlayerTransform(heroSess, 4.5, float64(surfaceY), 4.5, 0, 0, true)
	srv1.SetPlayerTransform(obsSess, 9.5, float64(surfaceY), 4.5, 180, 0, true)

	// Clear Hero inventory cleanly.
	for sl := 0; sl < world.PlayerInventorySlots; sl++ {
		heroSess.SetInventorySlot(sl, world.ItemStack{})
		server.SetSlotItemMeta(heroSess, sl, server.ItemMeta{})
		server.ClearSlotArmorTrim(heroSess, sl)
	}
	_ = srv1.SyncPlayerInventory(heroSess)

	heroWS := newE2EWorkstationClient(t, heroConn)
	heroWS.applyInitialPackets(heroJoinPkts)
	heroWS.drain(120 * time.Millisecond)

	obsDig := newDigE2EClient(t, obsConn, obsJoinPkts)
	obsDig.drain(150 * time.Millisecond)

	// =========================================================================
	// PHASE 2: Wood -> Crafting Table -> Tools & Furnace (Real TCP)
	// =========================================================================
	owCache := srv1.DimensionChunks(world.DimensionOverworld)
	oakLogPos := [3]int{6, surfaceY, 4}
	owCache.SetBlock(oakLogPos[0], oakLogPos[1], oakLogPos[2], world.StateOakLog)
	obsDig.clearEvents()

	var actionSeq int32 = 10
	// Start breaking oak_log in Survival with a wooden axe (break time ~1.5s, cracks visible to observer!).
	heroSess.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:wooden_axe", 1))
	_ = srv1.SyncPlayerInventory(heroSess)
	sendDigSetCarriedItem(t, heroConn, 0)
	heroWS.drain(80 * time.Millisecond)

	actionSeq++
	sendDigPlayerAction(t, heroConn, server.PlayerActionStartDestroyBlock, oakLogPos[0], oakLogPos[1], oakLogPos[2], 1, actionSeq)

	// Observer MUST receive PlayBlockDestruction crack stages up to 8..9 over TCP (progress >= 0.8 >= 0.7).
	obsDig.waitUntil(5*time.Second, "observer sees oak_log cracks up to stage 8..9", func() bool {
		return obsDig.hasDestruction(heroSess.EntityID, oakLogPos[0], oakLogPos[1], oakLogPos[2], 8, 9)
	})
	actionSeq++
	sendDigPlayerAction(t, heroConn, server.PlayerActionStopDestroyBlock, oakLogPos[0], oakLogPos[1], oakLogPos[2], 1, actionSeq)

	itemEntityTypeID := int32(server.ResolveEntityTypeID(world.ItemEntityTypeName))
	obsDig.waitUntil(3*time.Second, "observer sees oak_log broken, crack cleared, and log item spawned", func() bool {
		if !obsDig.hasBlockUpdate(oakLogPos[0], oakLogPos[1], oakLogPos[2], world.StateAir) {
			return false
		}
		if !obsDig.hasClearDestruction(heroSess.EntityID, oakLogPos[0], oakLogPos[1], oakLogPos[2]) {
			return false
		}
		for _, a := range obsDig.added {
			if a.TypeID == itemEntityTypeID {
				return true
			}
		}
		return false
	})
	if got := owCache.GetBlock(oakLogPos[0], oakLogPos[1], oakLogPos[2]); got != world.StateAir {
		t.Fatalf("oak_log block after break = %s, want air", world.BlockName(got))
	}

	// Move Hero onto the dropped oak_log over TCP to pick it up!
	sendDigMovePos(t, heroConn, float64(oakLogPos[0])+0.5, float64(surfaceY), float64(oakLogPos[2])+0.5, true)
	waitForCondition(t, 3*time.Second, "Hero picks up dropped oak_log", func() bool {
		for sl := 0; sl < world.PlayerInventorySlots; sl++ {
			if heroSess.InventorySlot(sl).ResolvedID() == "minecraft:oak_log" {
				return true
			}
		}
		return false
	})
	heroWS.drain(120 * time.Millisecond)

	// Unlock wood/crafting/furnace recipes and craft oak_planks -> crafting_table in 2x2 inventory grid over TCP!
	srv1.UnlockRecipesForInventory(heroSess)
	srv1.UnlockRecipesByNames(heroSess, []string{"minecraft:oak_planks", "minecraft:crafting_table", "minecraft:furnace"})
	_ = srv1.SyncPlayerInventory(heroSess)
	heroWS.drain(120 * time.Millisecond)

	planksDispID, okPlanks := heroWS.findDisplayID("minecraft:oak_planks", nil)
	craftTableDispID, okCT := heroWS.findDisplayID("minecraft:crafting_table", nil)
	furnaceDispID, okFurn := heroWS.findDisplayID("minecraft:furnace", nil)
	if !okPlanks || !okCT || !okFurn {
		t.Fatalf("missing recipes in recipe book: planks=%v crafting_table=%v furnace=%v", okPlanks, okCT, okFurn)
	}

	// Craft 4x oak_planks in player 2x2 inventory (containerID == 0) via PlaceRecipe + QuickMove.
	prevState := heroWS.stateID
	heroWS.sendPlaceRecipe(planksDispID, false)
	heroWS.waitUntil(3*time.Second, func() bool {
		return heroWS.stateID != prevState && !heroWS.slots[0].isEmpty() && heroWS.slots[0].Stack.ResolvedID() == "minecraft:oak_planks"
	})
	heroWS.clickQuickMove(0)
	if got := heroWS.countItemInSlots("minecraft:oak_planks", 9, 45); got < 4 {
		t.Fatalf("crafted oak_planks count = %d, want >= 4", got)
	}

	// Craft 1x crafting_table from 4x oak_planks in player 2x2 inventory!
	prevState = heroWS.stateID
	heroWS.sendPlaceRecipe(craftTableDispID, false)
	heroWS.waitUntil(3*time.Second, func() bool {
		return heroWS.stateID != prevState && !heroWS.slots[0].isEmpty() && heroWS.slots[0].Stack.ResolvedID() == "minecraft:crafting_table"
	})
	heroWS.clickQuickMove(0)
	if got := heroWS.countItemInSlots("minecraft:crafting_table", 9, 45); got < 1 {
		t.Fatalf("crafted crafting_table count = %d, want >= 1", got)
	}

	// Place crafting_table at (5, surfaceY, 6) via TCP PlayUseItemOn!
	craftTableSlot := -1
	for sl := 0; sl < world.PlayerInventorySlots; sl++ {
		if heroSess.InventorySlot(sl).ResolvedID() == "minecraft:crafting_table" {
			craftTableSlot = sl
			break
		}
	}
	if craftTableSlot < 0 {
		t.Fatal("crafting_table missing from Hero session inventory")
	}
	if craftTableSlot != world.HotbarContainerOffset+1 {
		heroSess.SetInventorySlot(world.HotbarContainerOffset+1, heroSess.InventorySlot(craftTableSlot))
		heroSess.SetInventorySlot(craftTableSlot, world.ItemStack{})
		_ = srv1.SyncPlayerInventory(heroSess)
	}
	sendDigSetCarriedItem(t, heroConn, 1)
	heroWS.drain(80 * time.Millisecond)

	craftTablePos := [3]int{5, surfaceY, 6}
	sendDigMovePos(t, heroConn, 4.5, float64(surfaceY), 4.5, true)
	heroWS.drain(60 * time.Millisecond)
	actionSeq++
	sendDigUseItemOn(t, heroConn, server.HandMain, craftTablePos[0], surfaceY-1, craftTablePos[2], 1, 0.5, 1.0, 0.5, actionSeq)
	waitForCondition(t, 2*time.Second, "crafting_table placed at (5, surfaceY, 6)", func() bool {
		return world.BlockName(owCache.GetBlock(craftTablePos[0], craftTablePos[1], craftTablePos[2])) == "minecraft:crafting_table"
	})
	heroWS.drain(80 * time.Millisecond)

	// Open placed crafting_table over TCP, craft a minecraft:furnace from 8x cobblestone!
	heroSess.SetInventorySlot(9, world.NewNamedItemStack("minecraft:cobblestone", 8))
	heroSess.SetInventorySlot(10, world.NewNamedItemStack("minecraft:raw_iron", 3))
	heroSess.SetInventorySlot(11, world.NewNamedItemStack("minecraft:coal", 4))
	_ = srv1.SyncPlayerInventory(heroSess)
	heroWS.drain(80 * time.Millisecond)

	_ = heroWS.openStationBlock(craftTablePos[0], craftTablePos[1], craftTablePos[2], server.MenuTypeCrafting, &actionSeq)
	prevState = heroWS.stateID
	heroWS.sendPlaceRecipe(furnaceDispID, false)
	heroWS.waitUntil(3*time.Second, func() bool {
		return heroWS.stateID != prevState && !heroWS.slots[0].isEmpty() && heroWS.slots[0].Stack.ResolvedID() == "minecraft:furnace"
	})
	heroWS.clickQuickMove(0)
	heroWS.closeOpenWindow()

	// Place crafted minecraft:furnace at (7, surfaceY, 6) over TCP!
	furnaceInvSlot := -1
	for sl := 0; sl < world.PlayerInventorySlots; sl++ {
		if heroSess.InventorySlot(sl).ResolvedID() == "minecraft:furnace" {
			furnaceInvSlot = sl
			break
		}
	}
	if furnaceInvSlot < 0 {
		t.Fatal("crafted furnace missing from Hero inventory")
	}
	heroSess.SetInventorySlot(world.HotbarContainerOffset+1, heroSess.InventorySlot(furnaceInvSlot))
	if furnaceInvSlot != world.HotbarContainerOffset+1 {
		heroSess.SetInventorySlot(furnaceInvSlot, world.ItemStack{})
	}
	_ = srv1.SyncPlayerInventory(heroSess)
	sendDigSetCarriedItem(t, heroConn, 1)
	heroWS.drain(80 * time.Millisecond)

	furnacePos := [3]int{7, surfaceY, 6}
	actionSeq++
	sendDigUseItemOn(t, heroConn, server.HandMain, furnacePos[0], surfaceY-1, furnacePos[2], 1, 0.5, 1.0, 0.5, actionSeq)
	waitForCondition(t, 2*time.Second, "furnace placed at (7, surfaceY, 6)", func() bool {
		return world.BlockName(owCache.GetBlock(furnacePos[0], furnacePos[1], furnacePos[2])) == "minecraft:furnace"
	})
	heroWS.drain(80 * time.Millisecond)

	// Open the placed furnace over TCP, insert raw_iron (slot 0) and coal (slot 1) via PlayContainerClick!
	_ = heroWS.openStationBlock(furnacePos[0], furnacePos[1], furnacePos[2], server.MenuTypeFurnace, &actionSeq)
	rawIronMenuSlot := heroWS.findMenuSlotByItem("minecraft:raw_iron", 3)
	coalMenuSlot := heroWS.findMenuSlotByItem("minecraft:coal", 3)
	if rawIronMenuSlot < 3 || coalMenuSlot < 3 {
		t.Fatalf("missing raw_iron (%d) or coal (%d) in furnace menu", rawIronMenuSlot, coalMenuSlot)
	}
	// Quick-move raw_iron -> furnace input slot 0, and coal -> furnace fuel slot 1.
	heroWS.clickQuickMove(int16(rawIronMenuSlot))
	coalMenuSlot = heroWS.findMenuSlotByItem("minecraft:coal", 3)
	heroWS.clickQuickMove(int16(coalMenuSlot))

	// Step furnace ticks -> verify mid-smelt progress (PlayContainerSetData) and iron_ingot output!
	for i := 0; i < 20; i++ {
		srv1.TickFurnaces()
	}
	heroWS.waitUntil(2*time.Second, func() bool {
		return heroWS.containerData[server.FurnaceDataLitTimeRemaining] > 0 &&
			heroWS.containerData[server.FurnaceDataCookingTimer] > 0
	})
	if !world.FurnaceStateLit(owCache.GetBlock(furnacePos[0], furnacePos[1], furnacePos[2])) {
		t.Fatal("expected Overworld furnace block state lit=true while smelting")
	}

	// Finish smelting 1st raw_iron (total 200 ticks -> 185 more ticks leaves 1 iron_ingot + mid-smelt 2nd).
	// Drain TCP client periodically so PlayContainerSetData updates don't fill the 256-packet outbound queue.
	for i := 0; i < 185; i++ {
		srv1.TickFurnaces()
		if i%15 == 14 {
			heroWS.drain(5 * time.Millisecond)
		}
	}
	heroWS.waitUntil(2*time.Second, func() bool {
		return !heroWS.slots[world.FurnaceSlotOutput].isEmpty() &&
			heroWS.slots[world.FurnaceSlotOutput].Stack.ResolvedID() == "minecraft:iron_ingot"
	})
	heroWS.closeOpenWindow()

	// =========================================================================
	// PHASE 3: Combat, Enchantments, & Hurt I-Frames (Real TCP)
	// =========================================================================
	sendDigChatCommand(t, heroConn, `give @s minecraft:diamond_sword[enchantments={"minecraft:sharpness":5,"minecraft:looting":3,"minecraft:fire_aspect":2}] 1`)
	waitForCondition(t, 2*time.Second, "Hero receives enchanted diamond_sword", func() bool {
		for sl := 0; sl < world.PlayerInventorySlots; sl++ {
			if heroSess.InventorySlot(sl).ResolvedID() == "minecraft:diamond_sword" {
				return true
			}
		}
		return false
	})
	// Move enchanted sword to hotbar slot 0 (container slot 36) and select slot 0.
	for sl := 0; sl < world.PlayerInventorySlots; sl++ {
		if heroSess.InventorySlot(sl).ResolvedID() == "minecraft:diamond_sword" && sl != world.HotbarContainerOffset {
			st := heroSess.InventorySlot(sl)
			meta := server.GetSlotItemMeta(heroSess, sl)
			heroSess.SetInventorySlot(world.HotbarContainerOffset, st)
			server.SetSlotItemMeta(heroSess, world.HotbarContainerOffset, meta)
			heroSess.SetInventorySlot(sl, world.ItemStack{})
			server.SetSlotItemMeta(heroSess, sl, server.ItemMeta{})
			break
		}
	}
	_ = srv1.SyncPlayerInventory(heroSess)
	sendDigSetCarriedItem(t, heroConn, 0)
	heroWS.drain(80 * time.Millisecond)

	// 3a. Hostile mob (Zombie, 9.0 HP): base 7.0 would NOT 1-shot; Sharpness V (+3.0=10.0) 1-shots -> exact 1x XP (5).
	clearOverworldXPOrbs(srv1)
	_, zombieXPBefore, _ := heroSess.Experience()
	zombieID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 5.5, float64(surfaceY), 4.5, server.MobTypeZombie)
	if err != nil {
		t.Fatalf("SpawnMob(zombie): %v", err)
	}
	srv1.SetMobHealth(zombieID, 9.0)
	heroSess.SetAttackStrengthTicks(30)
	sendAttackEntity2612(t, heroConn, zombieID)
	waitForCondition(t, 2*time.Second, "Sharpness V sword kills Zombie", func() bool {
		return srv1.Entities().Get(zombieID) == nil
	})
	_, zombieXPAfter, _ := heroSess.Experience()
	if xp := (zombieXPAfter - zombieXPBefore) + totalOverworldXPOrbs(srv1); xp != 5 {
		t.Fatalf("Zombie kill XP total (picked=%d + orbs=%d) = %d, want exact 1x (5)", zombieXPAfter-zombieXPBefore, totalOverworldXPOrbs(srv1), xp)
	}

	// 3b. Passive mob (Cow, 8.0 HP): Fire Aspect II drops minecraft:cooked_beef + exact 1x XP (2).
	clearOverworldXPOrbs(srv1)
	_, cowXPBefore, _ := heroSess.Experience()
	cowID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 5.5, float64(surfaceY), 3.5, server.MobTypeCow)
	if err != nil {
		t.Fatalf("SpawnMob(cow): %v", err)
	}
	srv1.SetMobHealth(cowID, 8.0)
	heroSess.SetAttackStrengthTicks(30)
	sendAttackEntity2612(t, heroConn, cowID)
	waitForCondition(t, 2*time.Second, "Fire Aspect sword kills Cow", func() bool {
		return srv1.Entities().Get(cowID) == nil
	})
	_, cowXPAfter, _ := heroSess.Experience()
	if xp := (cowXPAfter - cowXPBefore) + totalOverworldXPOrbs(srv1); xp != 2 {
		t.Fatalf("Cow kill XP total (picked=%d + orbs=%d) = %d, want exact 1x (2)", cowXPAfter-cowXPBefore, totalOverworldXPOrbs(srv1), xp)
	}
	foundCookedBeef := false
	for _, ent := range srv1.Entities().AppendAll(nil) {
		if ent.IsItem() && ent.EffectiveDimension() == world.DimensionOverworld && ent.Item.ResolvedID() == "minecraft:cooked_beef" {
			foundCookedBeef = true
			break
		}
	}
	if !foundCookedBeef {
		t.Fatal("expected Fire Aspect kill on Cow to drop minecraft:cooked_beef")
	}

	// 3c. Environmental campfire hurt i-frames: standing on lit campfire must NOT insta-kill!
	srv1.SetNaturalRegeneration(false)
	campfirePos := [3]int{8, surfaceY, 4}
	owCache.SetBlock(campfirePos[0], campfirePos[1], campfirePos[2], mustBlockState(t, "minecraft:campfire", map[string]string{"lit": "true"}))
	srv1.SetPlayerHealth(heroSess, 20.0, 20, 5.0)
	sendDigMovePos(t, heroConn, float64(campfirePos[0])+0.5, float64(surfaceY), float64(campfirePos[2])+0.5, true)
	waitForCondition(t, 2*time.Second, "Hero takes first campfire contact hit", func() bool {
		return heroSess.Health() < 20.0
	})
	// Immediately verify i-frames block subsequent rapid campfire contact ticks!
	hpAfterFirstHit := heroSess.Health()
	if heroSess.InvulnerableTicks() <= 10 {
		t.Fatalf("expected hurt i-frames (>10) after campfire hit, got %d", heroSess.InvulnerableTicks())
	}
	for i := 0; i < 6; i++ {
		srv1.TickAllPlayersCampfireContactDamage()
	}
	if heroSess.Health() != hpAfterFirstHit || heroSess.IsDead() {
		t.Fatalf("hurt i-frames failed to prevent rapid campfire damage: hp=%.1f (after first hit=%.1f) dead=%v",
			heroSess.Health(), hpAfterFirstHit, heroSess.IsDead())
	}
	// Step off campfire and remove it so Hero stays safe.
	sendDigMovePos(t, heroConn, 4.5, float64(surfaceY), 4.5, true)
	waitForCondition(t, 2*time.Second, "Hero steps off campfire", func() bool {
		snap := heroSess.Snapshot()
		return math.Abs(snap.X-4.5) < 0.2
	})
	owCache.SetBlock(campfirePos[0], campfirePos[1], campfirePos[2], world.StateAir)
	heroWS.drain(120 * time.Millisecond)

	// =========================================================================
	// PHASE 4: Tamed/Named Pet ("Rex") & Workstation/Bed POI (Real TCP)
	// =========================================================================
	wolfID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 5.5, float64(surfaceY), 5.5, server.MobTypeWolf)
	if err != nil {
		t.Fatalf("SpawnMob(wolf): %v", err)
	}
	heroSess.SetInventorySlot(world.HotbarContainerOffset+2, world.NewNamedItemStack("minecraft:bone", 64))
	_ = srv1.SyncPlayerInventory(heroSess)
	sendDigSetCarriedItem(t, heroConn, 2)
	heroWS.drain(60 * time.Millisecond)

	for attempt := 0; attempt < 40 && !srv1.IsMobTamed(wolfID); attempt++ {
		sendInteractEntity2612(t, heroConn, wolfID, server.HandMain, false)
		time.Sleep(15 * time.Millisecond)
	}
	waitForCondition(t, 2*time.Second, "Wolf tamed with bone over TCP", func() bool {
		return srv1.IsMobTamed(wolfID)
	})
	tamedSt, okTamed := srv1.GetTamedMobState(wolfID)
	if !okTamed || !tamedSt.Tamed || tamedSt.OwnerUUID != heroSess.Profile.UUID {
		t.Fatalf("tamed wolf state unexpected: ok=%v state=%+v", okTamed, tamedSt)
	}

	// Rename tamed Wolf to "Rex" using a renamed name_tag over TCP PlayInteractSB!
	heroSess.SetInventorySlot(world.HotbarContainerOffset+3, world.NewNamedItemStack("minecraft:name_tag", 1))
	server.SetSlotItemMeta(heroSess, world.HotbarContainerOffset+3, server.ItemMeta{CustomName: "Rex"})
	_ = srv1.SyncPlayerInventory(heroSess)
	sendDigSetCarriedItem(t, heroConn, 3)
	heroWS.drain(60 * time.Millisecond)

	sendInteractEntity2612(t, heroConn, wolfID, server.HandMain, false)
	waitForCondition(t, 2*time.Second, "Wolf renamed to Rex via name_tag over TCP", func() bool {
		return srv1.GetMobCustomName2612(wolfID) == "Rex"
	})
	// Keep Rex sitting at (5.5, surfaceY, 5.5) so he stays safely in chunk (0, 0).
	if !tamedSt.Sitting {
		sendDigSetCarriedItem(t, heroConn, 4) // empty slot
		heroWS.drain(40 * time.Millisecond)
		sendInteractEntity2612(t, heroConn, wolfID, server.HandMain, false)
		waitForCondition(t, 2*time.Second, "Wolf Rex sits", func() bool {
			st, ok := srv1.GetTamedMobState(wolfID)
			return ok && st.Sitting
		})
	}
	sendDigSetCarriedItem(t, heroConn, 0)
	heroWS.drain(60 * time.Millisecond)

	// Place workstation POI (lectern) and bed POI (red_bed head) in chunk (0, 0).
	lecternPos := [3]int{9, surfaceY, 6}
	bedHeadPos := [3]int{10, surfaceY, 6}
	owCache.SetBlock(lecternPos[0], lecternPos[1], lecternPos[2], mustBlockState(t, "minecraft:lectern", nil))
	owCache.SetBlock(bedHeadPos[0], bedHeadPos[1], bedHeadPos[2], mustBlockState(t, "minecraft:red_bed", map[string]string{
		"facing": "north", "part": "head", "occupied": "false",
	}))

	// =========================================================================
	// PHASE 5: Nether & End Dimension Flow (Real TCP)
	// =========================================================================
	// 5a. Build Overworld Nether portal at (16, surfaceY, 16) -> 8:1 Nether coords (~2, y, 2).
	owPortal := world.CreateNetherPortal(owCache, world.DimensionOverworld, 16, surfaceY, 16, world.PortalAxisX)
	if len(owPortal.InteriorPositions()) == 0 {
		t.Fatal("failed to create Overworld Nether portal")
	}
	// Switch briefly to Creative for instant portal entry (0-tick warmup keeps CI fast), then restore Survival after arrival.
	_ = srv1.SetPlayerGameMode(heroSess, server.GameModeCreative)
	srv1.SetPlayerPortalCooldown(heroSess, 0)
	_ = drainPlayPackets(t, heroConn, 100*time.Millisecond)
	_ = drainPlayPackets(t, obsConn, 100*time.Millisecond)

	sendDigMovePos(t, heroConn, 16.5, float64(surfaceY), 16.5, true)
	_, netherTransPkts, netherBatches, netherOutside := collectDimensionChangeAndChunksWithPeer(t, heroConn, obsConn, nil, wantChunks, 30*time.Second)
	if netherBatches == 0 || netherOutside != 0 {
		t.Fatalf("Nether chunk batching invalid: batches=%d outside=%d", netherBatches, netherOutside)
	}
	netherResp := decodePlayRespawnPacket(t, firstPacket(t, netherTransPkts, protocol.PlayRespawn).Body())
	if netherResp.SpawnInfo.DimensionKey != world.DimensionNether || netherResp.DataToKeep != protocol.RespawnKeepAllData {
		t.Fatalf("Nether PlayRespawn mismatch: %+v", netherResp)
	}
	// Verify LevelEvent(1032) portal sound packet.
	sawPortalLevelEvent := false
	for _, p := range netherTransPkts {
		if p.ID == protocol.PlayLevelEvent {
			ev := decodePlayLevelEventPacket(t, p.Body())
			if ev.EventType == 1032 {
				sawPortalLevelEvent = true
				break
			}
		}
	}
	if !sawPortalLevelEvent {
		t.Fatal("expected LevelEvent(1032) on Overworld -> Nether transition")
	}
	_, netherX, netherY, netherZ := decodePlayPositionTeleportID(t, firstPacket(t, netherTransPkts, protocol.PlayPlayerPosition).Body())
	// 16 / 8 == 2; allow standard portal search radius around (2, _, 2).
	if math.Abs(netherX-2.0) > 16.0 || math.Abs(netherZ-2.0) > 16.0 {
		t.Fatalf("Nether 8:1 coords out of range: got (%.2f, %.2f, %.2f), want near (2, _, 2)", netherX, netherY, netherZ)
	}
	_ = srv1.SetPlayerGameMode(heroSess, server.GameModeSurvival)

	// 5b. Nether furnace smelting (dimension-scoped blast_furnace in minecraft:the_nether!).
	netherFurnPos := [3]int{int(math.Floor(netherX)) + 2, int(math.Floor(netherY)), int(math.Floor(netherZ))}
	netherCache := srv1.DimensionChunks(world.DimensionNether)
	netherCache.SetBlock(netherFurnPos[0], netherFurnPos[1], netherFurnPos[2], mustBlockState(t, "minecraft:blast_furnace", map[string]string{
		"facing": "north", "lit": "false",
	}))
	srv1.SetFurnaceStateInDim(world.DimensionNether, world.FurnaceBlockEntity{
		ID: "minecraft:blast_furnace",
		X:  netherFurnPos[0], Y: netherFurnPos[1], Z: netherFurnPos[2],
		Items: [world.FurnaceSlotCount]world.ItemStack{
			world.NewNamedItemStack("minecraft:raw_gold", 2),
			world.NewNamedItemStack("minecraft:coal", 2),
			{},
		},
	})
	for i := 0; i < 105; i++ {
		srv1.TickFurnaces()
	}
	netherFurnSnap, okNF := srv1.FurnaceAtInDim(world.DimensionNether, netherFurnPos[0], netherFurnPos[1], netherFurnPos[2])
	if !okNF || netherFurnSnap.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:gold_ingot" {
		t.Fatalf("Nether blast_furnace failed to smelt gold_ingot: ok=%v snap=%+v", okNF, netherFurnSnap)
	}

	// 5c. Return to Overworld and travel through an End portal -> End obsidian platform + End Crystal interaction!
	if err := srv1.ChangePlayerDimension(heroSess, world.DimensionOverworld, 4.5, float64(surfaceY), 4.5, 0, 0); err != nil {
		t.Fatalf("ChangePlayerDimension(Overworld): %v", err)
	}
	collectDimensionChangeAndChunksWithPeer(t, heroConn, obsConn, nil, wantChunks, 30*time.Second)

	_, okPodium := srv1.EnsureEndExitPodium(true)
	if !okPodium {
		t.Fatal("EnsureEndExitPodium failed")
	}
	owCache.SetBlockWithLight(6, surfaceY, 8, mustBlockState(t, "minecraft:end_portal", nil))
	srv1.SetPlayerPortalCooldown(heroSess, 0)
	_ = drainPlayPackets(t, heroConn, 100*time.Millisecond)

	sendDigMovePos(t, heroConn, 6.5, float64(surfaceY), 8.5, true)
	_, endTransPkts, endBatches, endOutside := collectDimensionChangeAndChunksWithPeer(t, heroConn, obsConn, nil, wantChunks, 30*time.Second)
	if endBatches == 0 || endOutside != 0 {
		t.Fatalf("End chunk batching invalid: batches=%d outside=%d", endBatches, endOutside)
	}
	endResp := decodePlayRespawnPacket(t, firstPacket(t, endTransPkts, protocol.PlayRespawn).Body())
	if endResp.SpawnInfo.DimensionKey != world.DimensionEnd {
		t.Fatalf("End PlayRespawn dimension = %q, want %q", endResp.SpawnInfo.DimensionKey, world.DimensionEnd)
	}
	_, endX, endY, endZ := decodePlayPositionTeleportID(t, firstPacket(t, endTransPkts, protocol.PlayPlayerPosition).Body())
	if math.Abs(endX-100.5) > 0.01 || math.Abs(endY-49.0) > 0.01 || math.Abs(endZ-0.5) > 0.01 {
		t.Fatalf("End arrival coords = (%.2f, %.2f, %.2f), want (100.5, 49.0, 0.5)", endX, endY, endZ)
	}

	// Place an End Crystal on the End obsidian platform at (101, 48, 0) over TCP PlayUseItemOn, then destroy it via PlayAttackSB!
	heroSess.SetInventorySlot(world.HotbarContainerOffset+5, world.NewNamedItemStack(server.EndCrystalItemID, 1))
	_ = srv1.SyncPlayerInventory(heroSess)
	sendDigSetCarriedItem(t, heroConn, 5)
	_ = drainPlayPackets(t, heroConn, 80*time.Millisecond)

	actionSeq++
	sendDigUseItemOn(t, heroConn, server.HandMain, 101, 48, 0, 1, 0.5, 1.0, 0.5, actionSeq)
	var crystalID int32
	waitForCondition(t, 2*time.Second, "End Crystal placed on obsidian platform", func() bool {
		crystals := srv1.EndCrystalsInDimension(world.DimensionEnd)
		for _, cr := range crystals {
			if math.Abs(cr.X-101.5) < 0.6 && math.Abs(cr.Z-0.5) < 0.6 {
				crystalID = cr.EntityID
				return true
			}
		}
		return false
	})
	sendDigSetCarriedItem(t, heroConn, 0)
	_ = drainPlayPackets(t, heroConn, 60*time.Millisecond)
	// Grant brief Resistance V so punching the End Crystal 1 block away doesn't kill Hero & drop inventory!
	_ = srv1.ApplyPlayerEffect(heroSess, server.NewStatusEffectInstance(server.EffectResistance, 200, 4))
	sendAttackEntity2612(t, heroConn, crystalID)
	waitForCondition(t, 2*time.Second, "End Crystal destroyed via TCP PlayAttackSB", func() bool {
		_, alive := srv1.GetEndCrystalState(crystalID)
		return !alive
	})
	_ = srv1.ClearPlayerEffects(heroSess)

	// Return Hero cleanly to Overworld at (4.5, surfaceY, 4.5) for Phase 6 & Phase 7.
	if err := srv1.ChangePlayerDimension(heroSess, world.DimensionOverworld, 4.5, float64(surfaceY), 4.5, 0, 0); err != nil {
		t.Fatalf("ChangePlayerDimension(Overworld after End): %v", err)
	}
	collectDimensionChangeAndChunksWithPeer(t, heroConn, obsConn, nil, wantChunks, 30*time.Second)

	// =========================================================================
	// PHASE 6: Live Reconfiguration & 26.1.2 Commands (Real TCP)
	// =========================================================================
	_ = drainPlayPackets(t, heroConn, 100*time.Millisecond)
	_ = drainPlayPackets(t, obsConn, 100*time.Millisecond)

	// 6a. /version over TCP -> PlaySystemChat containing "26.1.2" and "775".
	sendDigChatCommand(t, heroConn, "version")
	verPkts := readPlayPacketsUntil(t, heroConn, 2*time.Second, func(pkt protocol.Packet, all []protocol.Packet) bool {
		return pkt.ID == protocol.PlaySystemChat && strings.Contains(string(pkt.Data), "26.1.2")
	})
	if len(verPkts) == 0 || !strings.Contains(string(verPkts[len(verPkts)-1].Data), "775") {
		t.Fatal("expected /version PlaySystemChat containing Minecraft 26.1.2 (protocol 775)")
	}

	// 6b. /waypoint list & /waypoint modify over TCP -> Observer receives PlayWaypoint (0x8a)!
	sendDigChatCommand(t, heroConn, "waypoint list")
	_ = readPlayPacketsUntil(t, heroConn, 2*time.Second, func(pkt protocol.Packet, all []protocol.Packet) bool {
		return pkt.ID == protocol.PlaySystemChat && strings.Contains(string(pkt.Data), heroName)
	})
	sendDigChatCommand(t, heroConn, fmt.Sprintf("waypoint modify %s color red", heroName))
	wpObsPkts := readPlayPacketsUntil(t, obsConn, 2*time.Second, func(pkt protocol.Packet, all []protocol.Packet) bool {
		return pkt.ID == protocol.PlayWaypoint
	})
	wpDec, err := DecodeWaypointPacket(wpObsPkts[len(wpObsPkts)-1].Body())
	if err != nil {
		t.Fatalf("DecodeWaypointPacket: %v", err)
	}
	if !wpDec.IsUUID || wpDec.UUID != heroSess.Profile.UUID || !wpDec.Icon.HasColor || wpDec.Icon.ColorRGB != 0xFF5555 {
		t.Fatalf("unexpected PlayWaypoint packet on Observer: %+v", wpDec)
	}

	// 6c. /dialog show & /dialog clear over TCP -> Hero receives PlayShowDialog (0x8c) and PlayClearDialog (0x8b)!
	sendDigChatCommand(t, heroConn, "dialog show @s minecraft:server_links")
	showDlgPkts := readPlayPacketsUntil(t, heroConn, 2*time.Second, func(pkt protocol.Packet, all []protocol.Packet) bool {
		return pkt.ID == protocol.PlayShowDialog
	})
	isInline, regIdx, _, err := DecodeShowDialogPacket(showDlgPkts[len(showDlgPkts)-1].Data)
	if err != nil || isInline || regIdx != 2 {
		t.Fatalf("DecodeShowDialogPacket(server_links) = (inline=%v, idx=%d, err=%v), want (false, 2, nil)", isInline, regIdx, err)
	}
	sendDigChatCommand(t, heroConn, "dialog clear @s")
	_ = readPlayPacketsUntil(t, heroConn, 2*time.Second, func(pkt protocol.Packet, all []protocol.Packet) bool {
		return pkt.ID == protocol.PlayClearDialog
	})

	// Disconnect Observer cleanly before /reload so Hero drives Play -> Configuration -> Play cleanly.
	_ = obsConn.Close()
	waitForCondition(t, 2*time.Second, "Observer disconnects", func() bool {
		return srv1.PlayerCount() == 1
	})

	// 6d. Live Play -> Configuration -> Play reconfiguration via /reload!
	beforeReconfigEntityID := heroSess.EntityID
	_ = drainPlayPackets(t, heroConn, 100*time.Millisecond)
	sendDigChatCommand(t, heroConn, "reload")

	_ = readPlayPacketsUntil(t, heroConn, 3*time.Second, func(pkt protocol.Packet, all []protocol.Packet) bool {
		return pkt.ID == protocol.PlayStartConfiguration
	})
	if err := heroConn.Send(protocol.PlayConfigurationAcknowledged, nil); err != nil {
		t.Fatalf("send PlayConfigurationAcknowledged: %v", err)
	}
	heroConn.SetState(protocol.StateConfiguration)

	// Reconfiguration Configuration phase: read until ConfigKnownPacksCB, reply with core pack, read until ConfigFinishClientbound.
	if err := heroConn.raw.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("SetDeadline(reconfig): %v", err)
	}
	for {
		pkt, err := heroConn.ReadPacket()
		if err != nil {
			t.Fatalf("reconfig read before KnownPacks: %v", err)
		}
		if pkt.ID == protocol.ConfigKnownPacksCB {
			break
		}
	}
	kpW := protocol.NewWriter(32)
	kpW.VarInt(1).String(registry.CorePack.Namespace).String(registry.CorePack.ID).String(registry.CorePack.Version)
	if err := heroConn.SendWriter(protocol.ConfigKnownPacksServer, kpW); err != nil {
		t.Fatalf("send ConfigKnownPacksServer(reconfig): %v", err)
	}
	reconfigRegCount := 0
	for {
		pkt, err := heroConn.ReadPacket()
		if err != nil {
			t.Fatalf("reconfig read registries/finish: %v", err)
		}
		if pkt.ID == protocol.ConfigRegistryData {
			reconfigRegCount++
		}
		if pkt.ID == protocol.ConfigFinishClientbound {
			break
		}
	}
	if reconfigRegCount != len(registry.Synced()) {
		t.Fatalf("reconfig ConfigRegistryData count = %d, want %d", reconfigRegCount, len(registry.Synced()))
	}
	if err := heroConn.Send(protocol.ConfigFinishServerbound, nil); err != nil {
		t.Fatalf("send ConfigFinishServerbound(reconfig): %v", err)
	}
	heroConn.SetState(protocol.StatePlay)

	var reconfigEntityID int32
	sawReconfigContent := false
	sawReconfigCommands := false
	reenterDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(reenterDeadline) && (!sawReconfigCommands || !sawReconfigContent || reconfigEntityID == 0) {
		pkt, err := heroConn.ReadPacket()
		if err != nil {
			t.Fatalf("read re-entered Play packet: %v", err)
		}
		switch pkt.ID {
		case protocol.PlayLogin:
			reconfigEntityID = decodePlayLoginPacket(t, pkt.Body()).EntityID
		case protocol.PlayContainerSetContent:
			sawReconfigContent = true
		case protocol.PlayCommands:
			sawReconfigCommands = true
		case protocol.PlayPlayerPosition:
			if tpID, err := pkt.Body().VarInt(); err == nil {
				_ = heroConn.SendWriter(protocol.PlayAcceptTeleport, protocol.NewWriter(5).VarInt(tpID))
			}
		case protocol.PlayChunkBatchFinished:
			_ = heroConn.SendWriter(protocol.PlayChunkBatchReceivedSB, protocol.NewWriter(4).Float32(16.0))
		}
	}
	_ = heroConn.raw.SetDeadline(time.Time{})
	if reconfigEntityID != beforeReconfigEntityID {
		t.Fatalf("reconfiguration changed EntityID: got %d, want %d", reconfigEntityID, beforeReconfigEntityID)
	}
	if gotSword := heroSess.InventorySlot(world.HotbarContainerOffset); gotSword.ResolvedID() != "minecraft:diamond_sword" {
		t.Fatalf("reconfiguration lost Hero's diamond_sword: got %+v", gotSword)
	}

	// =========================================================================
	// PHASE 7: Full SaveAll -> Clean Shutdown -> Fresh Server Restart from Disk
	// =========================================================================
	// Record deterministic Hero state right before disconnect & shutdown.
	srv1.SetPlayerHealth(heroSess, 17.5, 18, 3.0)
	_ = srv1.SetPlayerExperience(heroSess, 7, server.TotalXPForLevel(7)+11, 0.5)
	srv1.SetPlayerTransform(heroSess, 4.5, float64(surfaceY), 4.5, 45.0, 10.0, true)
	heroUUID := heroSess.Profile.UUID
	savedXP := heroSess.TotalExperience()
	savedLevel := heroSess.ExperienceLevel()

	_ = heroConn.Close()
	waitForCondition(t, 3*time.Second, "Hero disconnects from srv1", func() bool {
		return srv1.PlayerCount() == 0
	})
	shutdown1Once.Do(shutdown1)

	// 7a. Disk checks BEFORE restart: zero .tmp files, valid MC 26.1.2 (DataVersion=4790) Anvil entities & POI!
	assertNoTmpFilesInTree(t, worldDir)

	entitiesMCA := filepath.Join(worldDir, "entities", "r.0.0.mca")
	if _, err := os.Stat(entitiesMCA); err != nil {
		t.Fatalf("expected Anvil %s to exist on disk: %v", entitiesMCA, err)
	}
	const wantDataVersion int32 = 4790
	if world.CurrentDataVersion != wantDataVersion {
		t.Fatalf("world.CurrentDataVersion = %d, want %d", world.CurrentDataVersion, wantDataVersion)
	}
	entRoot := readAnvilChunkRootNBT(t, filepath.Join(worldDir, "entities"), 0, 0)
	if dvTag, ok := entRoot.Get("DataVersion"); !ok || int32(dvTag.(nbt.Int)) != wantDataVersion {
		t.Fatalf("entities/r.0.0.mca DataVersion = %v (ok=%v), want 4790", dvTag, ok)
	}
	foundRexInAnvil := false
	if listTag, ok := entRoot.Get("Entities"); ok {
		if lst, ok := listTag.(nbt.List); ok {
			for _, elem := range lst.Elems {
				c, ok := elem.(*nbt.Compound)
				if !ok {
					continue
				}
				idTag, _ := c.Get("id")
				nameTag, _ := c.Get("CustomName")
				if idStr, ok := idTag.(nbt.String); ok && string(idStr) == server.MobTypeWolf {
					if nameStr, ok := nameTag.(nbt.String); ok && strings.Contains(string(nameStr), "Rex") {
						foundRexInAnvil = true
						break
					}
				}
			}
		}
	}
	if !foundRexInAnvil {
		t.Fatal("Wolf \"Rex\" missing from Anvil entities/r.0.0.mca chunk (0,0)")
	}

	poiMCA := filepath.Join(worldDir, "poi", "r.0.0.mca")
	if _, err := os.Stat(poiMCA); err != nil {
		t.Fatalf("expected Anvil %s to exist on disk: %v", poiMCA, err)
	}
	poiRoot := readAnvilChunkRootNBT(t, filepath.Join(worldDir, "poi"), 0, 0)
	if dvTag, ok := poiRoot.Get("DataVersion"); !ok || int32(dvTag.(nbt.Int)) != wantDataVersion {
		t.Fatalf("poi/r.0.0.mca DataVersion = %v (ok=%v), want 4790", dvTag, ok)
	}
	if secTag, ok := poiRoot.Get("Sections"); !ok || secTag == nil {
		t.Fatal("poi/r.0.0.mca missing Sections compound")
	}

	// 7b. Boot brand-new srv2 against the exact same worldDir!
	srv2, addr2, shutdown2 := startServer(t)
	defer shutdown2()

	// Verify blocks survived.
	owCache2 := srv2.DimensionChunks(world.DimensionOverworld)
	if got := world.BlockName(owCache2.GetBlock(craftTablePos[0], craftTablePos[1], craftTablePos[2])); got != "minecraft:crafting_table" {
		t.Fatalf("reloaded crafting_table block = %q, want minecraft:crafting_table", got)
	}
	if got := world.BlockName(owCache2.GetBlock(furnacePos[0], furnacePos[1], furnacePos[2])); got != "minecraft:furnace" {
		t.Fatalf("reloaded furnace block = %q, want minecraft:furnace", got)
	}
	if got := world.BlockName(owCache2.GetBlock(lecternPos[0], lecternPos[1], lecternPos[2])); got != "minecraft:lectern" {
		t.Fatalf("reloaded lectern block = %q, want minecraft:lectern", got)
	}

	// Verify Overworld & Nether furnace contents survived!
	owFurn2, okOWF2 := srv2.FurnaceAtInDim(world.DimensionOverworld, furnacePos[0], furnacePos[1], furnacePos[2])
	if !okOWF2 || owFurn2.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:iron_ingot" {
		t.Fatalf("reloaded Overworld furnace contents mismatch: ok=%v snap=%+v", okOWF2, owFurn2)
	}
	netherFurn2, okNF2 := srv2.FurnaceAtInDim(world.DimensionNether, netherFurnPos[0], netherFurnPos[1], netherFurnPos[2])
	if !okNF2 || netherFurn2.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:gold_ingot" {
		t.Fatalf("reloaded Nether blast_furnace contents mismatch: ok=%v snap=%+v", okNF2, netherFurn2)
	}

	// Verify tamed/named Wolf "Rex" survived via Anvil entities/r.0.0.mca!
	var rexID2 int32
	wolfCount2 := 0
	for _, ent := range srv2.Entities().AppendAll(nil) {
		if ent.TypeName == server.MobTypeWolf {
			wolfCount2++
			rexID2 = ent.ID
		}
	}
	if wolfCount2 != 1 {
		t.Fatalf("reloaded wolf count = %d, want 1", wolfCount2)
	}
	if gotName := srv2.GetMobCustomName2612(rexID2); gotName != "Rex" {
		t.Fatalf("reloaded wolf name = %q, want Rex", gotName)
	}
	if st2, ok := srv2.GetTamedMobState(rexID2); !ok || !st2.Tamed || st2.OwnerUUID != heroUUID {
		t.Fatalf("reloaded wolf tamed state mismatch: ok=%v state=%+v", ok, st2)
	}

	// 7c. Reconnect Hero over real TCP to srv2 and verify inventory, XP, health, and position!
	heroConn2 := dialServerWithRetry(t, addr2)
	defer func() { _ = heroConn2.Close() }()
	runE2ELoginAndConfiguration(t, heroConn2, heroName, viewDist)
	rejoinPkts, _, _, _ := collectPlayJoinAndChunks(t, heroConn2, wantChunks)
	_ = heroConn2.raw.SetDeadline(time.Time{})
	_ = heroConn2.Send(protocol.PlayPlayerLoaded, nil)

	_, rx, ry, rz := decodePlayPositionTeleportID(t, firstPacket(t, rejoinPkts, protocol.PlayPlayerPosition).Body())
	if math.Abs(rx-4.5) > 0.01 || math.Abs(ry-float64(surfaceY)) > 0.01 || math.Abs(rz-4.5) > 0.01 {
		t.Fatalf("rejoined Hero position = (%.2f, %.2f, %.2f), want (4.5, %d, 4.5)", rx, ry, rz, surfaceY)
	}
	hpR := firstPacket(t, rejoinPkts, protocol.PlaySetHealth).Body()
	rejoinHP, _ := hpR.Float32()
	if math.Abs(float64(rejoinHP-17.5)) > 0.01 {
		t.Fatalf("rejoined Hero PlaySetHealth = %v, want 17.5", rejoinHP)
	}

	heroSess2 := findOnlineSession(t, srv2, heroName)
	if heroSess2.ExperienceLevel() != savedLevel || heroSess2.TotalExperience() != savedXP {
		t.Fatalf("rejoined Hero XP mismatch: got (level=%d, total=%d), want (level=%d, total=%d)",
			heroSess2.ExperienceLevel(), heroSess2.TotalExperience(), savedLevel, savedXP)
	}
	sword2 := heroSess2.InventorySlot(world.HotbarContainerOffset)
	meta2 := server.GetSlotItemMeta(heroSess2, world.HotbarContainerOffset)
	if sword2.ResolvedID() != "minecraft:diamond_sword" ||
		meta2.Enchantments["minecraft:sharpness"] != 5 ||
		meta2.Enchantments["minecraft:looting"] != 3 ||
		meta2.Enchantments["minecraft:fire_aspect"] != 2 {
		t.Fatalf("rejoined Hero enchanted sword mismatch: stack=%+v meta=%+v", sword2, meta2)
	}
}
