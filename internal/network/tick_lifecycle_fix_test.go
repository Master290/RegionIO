package network

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestServerTickLoopSurvivesFirstPlayerDisconnectAndStopsCleanly(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	joinPlayer := func(name string) (*handler, context.CancelFunc) {
		rec := &recordingConn{}
		ctx, cancel := context.WithCancel(context.Background())
		h := &handler{
			conn: NewConn(rec),
			srv:  srv,
			log:  slog.Default(),
			ctx:  ctx,
		}
		h.conn.Profile = server.Profile{Name: name, UUID: server.OfflineUUID(name)}
		h.conn.SetState(protocol.StatePlay)
		if err := h.beginPlay(); err != nil {
			cancel()
			t.Fatalf("beginPlay(%s): %v", name, err)
		}
		return h, cancel
	}

	// Player 1 and Player 2 both join.
	h1, cancel1 := joinPlayer("FirstPlayer")
	h2, cancel2 := joinPlayer("SecondPlayer")
	defer func() {
		cancel2()
		srv.UnregisterPlayer(h2.session)
	}()

	rawDone, ok := activeServerTickLoops.Load(srv)
	if !ok {
		t.Fatal("expected activeServerTickLoops entry after players joined")
	}
	loopDone := rawDone.(chan struct{})

	// Player 1 disconnects while Player 2 remains online.
	cancel1()
	srv.UnregisterPlayer(h1.session)
	time.Sleep(120 * time.Millisecond)

	select {
	case <-loopDone:
		t.Fatal("serverTickLoop exited when Player 1 disconnected while Player 2 is still online")
	default:
	}

	// Verify ticks are still actively running for Player 2 by spawning an XP orb and observing its age advance.
	orbID, _ := srv.SpawnExperienceOrb(80.5, float64(world.FlatSurfaceY+1), 80.5, 5)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if orb := srv.Entities().Get(orbID); orb != nil && orb.Age >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("serverTickLoop stopped ticking after Player 1 disconnected while Player 2 stayed online")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Now Player 2 disconnects (0 active play connections): tick loop must stop cleanly without RequestStop().
	cancel2()
	srv.UnregisterPlayer(h2.session)
	select {
	case <-loopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("serverTickLoop did not stop after last player disconnected")
	}

	// Player 3 joins later: tick loop restarts and stops cleanly on srv.RequestStop().
	h3, cancel3 := joinPlayer("ThirdPlayer")
	defer func() {
		cancel3()
		srv.UnregisterPlayer(h3.session)
	}()
	rawDone3, ok := activeServerTickLoops.Load(srv)
	if !ok {
		t.Fatal("expected serverTickLoop to restart when Player 3 joined")
	}
	loopDone3 := rawDone3.(chan struct{})

	if err := srv.RequestStop(); err != nil {
		t.Fatalf("RequestStop: %v", err)
	}
	select {
	case <-loopDone3:
	case <-time.After(2 * time.Second):
		t.Fatal("serverTickLoop did not stop on srv.RequestStop()")
	}
}

func TestServerTickLoopAndStartSpawningSingleTickAllSubsystems(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	srv.SetDifficulty(server.DifficultyEasy)

	rec := &recordingConn{}
	playerCtx, cancelPlayer := context.WithCancel(context.Background())
	h := &handler{
		conn: NewConn(rec),
		srv:  srv,
		log:  slog.Default(),
		ctx:  playerCtx,
	}
	h.conn.Profile = server.Profile{Name: "SingleTickHero", UUID: server.OfflineUUID("SingleTickHero")}
	h.conn.SetState(protocol.StatePlay)

	// Start StartSpawning BEFORE player joins so both loops run concurrently.
	spawnCtx, cancelSpawn := context.WithCancel(context.Background())
	srv.StartSpawning(spawnCtx, nil)
	defer cancelSpawn()

	if err := h.beginPlay(); err != nil {
		t.Fatalf("beginPlay: %v", err)
	}
	defer func() {
		cancelPlayer()
		srv.UnregisterPlayer(h.session)
	}()

	feetY := float64(world.FlatSurfaceY + 1)
	_ = srv.SetPlayerGameMode(h.session, server.GameModeSurvival)
	srv.SetPlayerTransform(h.session, 16.5, feetY, 16.5, 0, 0, true)

	// Set up brewing stand, lingering cloud, active raid, and XP orb after pausing by measuring start snapshots.
	bx, by, bz := 4, world.FlatSurfaceY+1, 4
	srv.Chunks().SetBlock(bx, by, bz, server.BrewingStandBlockState(false, false, false))
	srv.SetBrewingSlot(bx, by, bz, server.BrewingStandSlotBottle0, world.NewNamedItemStack("minecraft:potion", 1), server.PotionWater)
	srv.SetBrewingSlot(bx, by, bz, server.BrewingStandSlotIngredient, world.NewNamedItemStack("minecraft:nether_wart", 1), "")
	srv.SetBrewingSlot(bx, by, bz, server.BrewingStandSlotFuel, world.NewNamedItemStack("minecraft:blaze_powder", 1), "")
	srv.TickBrewingStandAt(bx, by, bz)

	cloudID := srv.SpawnCreeperLingeringCloud(world.DimensionOverworld, 40.5, feetY, 40.5, []server.StatusEffectInstance{
		server.NewStatusEffectInstance(server.EffectSpeed, 200, 0),
	})
	if cloudID <= 0 {
		t.Fatalf("SpawnCreeperLingeringCloud returned %d", cloudID)
	}

	if _, err := srv.SpawnVillager(20.5, feetY, 20.5, server.VillagerProfessionFarmer, 1); err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	srv.ApplyPlayerEffect(h.session, server.NewStatusEffectInstance(server.EffectRaidOmen, 1, 0))
	srv.TickRaids()

	orbID, _ := srv.SpawnExperienceOrb(80.5, feetY, 80.5, 5)
	if orbID <= 0 {
		t.Fatalf("SpawnExperienceOrb returned %d", orbID)
	}

	startGameTime, _ := srv.WorldTime()
	standStart, _ := srv.BrewingStandAt(bx, by, bz)
	cloudsStart := srv.ActiveLingeringClouds()
	raidsStart := srv.ActiveRaids()
	orbStart := srv.Entities().Get(orbID)
	if len(cloudsStart) != 1 || len(raidsStart) != 1 || orbStart == nil {
		t.Fatalf("unexpected initial state: clouds=%d raids=%d orb=%v", len(cloudsStart), len(raidsStart), orbStart)
	}

	// Let both StartSpawning and serverTickLoop run together for ~10 ticks.
	time.Sleep(550 * time.Millisecond)

	// Stop serverTickLoop BEFORE StartSpawning so serverTickLoop cannot observe
	// IsSpawningActive() == false during shutdown and run extra fallback ticks.
	cancelPlayer()
	if rawDone, ok := activeServerTickLoops.Load(srv); ok {
		select {
		case <-rawDone.(chan struct{}):
		case <-time.After(2 * time.Second):
			t.Fatal("serverTickLoop did not stop in time")
		}
	}
	cancelSpawn()
	stopDeadline := time.Now().Add(2 * time.Second)
	for srv.IsSpawningActive() {
		if time.Now().After(stopDeadline) {
			t.Fatal("StartSpawning did not stop in time")
		}
		time.Sleep(10 * time.Millisecond)
	}

	endGameTime, _ := srv.WorldTime()
	elapsedTicks := endGameTime - startGameTime
	if elapsedTicks < 5 {
		t.Fatalf("elapsedTicks = %d, want >= 5", elapsedTicks)
	}

	standEnd, _ := srv.BrewingStandAt(bx, by, bz)
	cloudsEnd := srv.ActiveLingeringClouds()
	raidsEnd := srv.ActiveRaids()
	orbEnd := srv.Entities().Get(orbID)

	brewDelta := int64(standStart.BrewTime - standEnd.BrewTime)
	cloudDelta := int64(cloudsEnd[0].Age - cloudsStart[0].Age)
	raidDelta := raidsEnd[0].TicksActive - raidsStart[0].TicksActive
	orbDelta := int64(orbEnd.Age - orbStart.Age)

	// Allow ±1 tick tolerance because start snapshots were taken while entityTickLoop was already running.
	checkNear := func(name string, got, want int64) {
		t.Helper()
		diff := got - want
		if diff < -1 || diff > 1 {
			t.Errorf("%s advanced %d ticks while world clock advanced %d ticks (expected 1:1, no double/triple ticking)", name, got, want)
		}
	}
	checkNear("BrewingStand", brewDelta, elapsedTicks)
	checkNear("LingeringCloud", cloudDelta, elapsedTicks)
	checkNear("Raid", raidDelta, elapsedTicks)
	checkNear("ExperienceOrb", orbDelta, elapsedTicks)
}

func TestServerTickLoopStandaloneTicksTrialSpawnersAndSingleTicksLingeringClouds(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	rec := &recordingConn{}
	ctx, cancel := context.WithCancel(context.Background())
	h := &handler{
		conn: NewConn(rec),
		srv:  srv,
		log:  slog.Default(),
		ctx:  ctx,
	}
	h.conn.Profile = server.Profile{Name: "StandaloneTester", UUID: server.OfflineUUID("StandaloneTester")}
	h.conn.SetState(protocol.StatePlay)
	if err := h.beginPlay(); err != nil {
		cancel()
		t.Fatalf("beginPlay: %v", err)
	}
	defer func() {
		cancel()
		srv.UnregisterPlayer(h.session)
	}()

	feetY := float64(world.FlatSurfaceY + 1)
	_ = srv.SetPlayerGameMode(h.session, server.GameModeSurvival)
	srv.SetPlayerTransform(h.session, 16.5, feetY, 16.5, 0, 0, true)

	// Trial spawner next to player should activate via standalone serverTickLoop.
	tx, ty, tz := 18, world.FlatSurfaceY+1, 16
	srv.Chunks().SetBlock(tx, ty, tz, server.MakeTrialSpawnerBlockState(server.TrialSpawnerStateInactive, false))
	_ = srv.EnsureTrialSpawnerAt(world.DimensionOverworld, tx, ty, tz)
	srv.SetTrialSpawnerMobSpawnHook(func(dimName string, sx, sy, sz int, entityTypeID, equipTable string, ominous bool, spawnX, spawnY, spawnZ float64) (int32, bool) {
		return 99002, true
	})
	srv.SetTrialSpawnerMobAliveHook(func(dimName string, entityID int32) bool {
		return true
	})

	// Lingering cloud and brewing stand in standalone mode should advance at ~1x (20 TPS), not 2x (40 TPS).
	bx, by, bz := 4, world.FlatSurfaceY+1, 4
	srv.Chunks().SetBlock(bx, by, bz, server.BrewingStandBlockState(false, false, false))
	srv.SetBrewingSlot(bx, by, bz, server.BrewingStandSlotBottle0, world.NewNamedItemStack("minecraft:potion", 1), server.PotionWater)
	srv.SetBrewingSlot(bx, by, bz, server.BrewingStandSlotIngredient, world.NewNamedItemStack("minecraft:nether_wart", 1), "")
	srv.SetBrewingSlot(bx, by, bz, server.BrewingStandSlotFuel, world.NewNamedItemStack("minecraft:blaze_powder", 1), "")
	srv.TickBrewingStandAt(bx, by, bz)

	srv.SpawnCreeperLingeringCloud(world.DimensionOverworld, 40.5, feetY, 40.5, []server.StatusEffectInstance{
		server.NewStatusEffectInstance(server.EffectSpeed, 200, 0),
	})
	standStart, _ := srv.BrewingStandAt(bx, by, bz)
	cloudsStart := srv.ActiveLingeringClouds()

	time.Sleep(350 * time.Millisecond)
	cancel()
	if rawDone, ok := activeServerTickLoops.Load(srv); ok {
		select {
		case <-rawDone.(chan struct{}):
		case <-time.After(2 * time.Second):
			t.Fatal("serverTickLoop did not stop")
		}
	}

	standEnd, _ := srv.BrewingStandAt(bx, by, bz)
	cloudsEnd := srv.ActiveLingeringClouds()
	brewDelta := int(standStart.BrewTime - standEnd.BrewTime)
	cloudDelta := int(cloudsEnd[0].Age - cloudsStart[0].Age)
	if brewDelta < 3 {
		t.Fatalf("expected standalone serverTickLoop to advance brewing stand, brewDelta=%d", brewDelta)
	}
	if diff := cloudDelta - brewDelta; diff < -1 || diff > 1 {
		t.Fatalf("standalone serverTickLoop double-ticked lingering clouds: cloudDelta=%d vs brewDelta=%d", cloudDelta, brewDelta)
	}

	spawnerState, _, ok := server.ParseTrialSpawnerBlockState(srv.Chunks().GetBlock(tx, ty, tz))
	if !ok || spawnerState != server.TrialSpawnerStateActive {
		t.Fatalf("trial spawner state = %q (ok=%v), want %q", spawnerState, ok, server.TrialSpawnerStateActive)
	}
}

func TestClientInfoStoredOnHandlerAndSetTestBlockDoesNotUpdateSign(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.MaxViewDistance = 8
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	// 1. Client sends ConfigClientInformation and disconnects in Configuration (never enters Play).
	cfgRec := &recordingConn{}
	cfgHandler := &handler{
		conn: NewConn(cfgRec),
		srv:  srv,
		log:  slog.Default(),
	}
	cfgHandler.conn.SetState(protocol.StateConfiguration)
	cfgInfo := server.ClientInformationState{
		Language:           "fr_fr",
		ViewDistance:       6,
		ChatVisibility:     0,
		ChatColors:         true,
		ModelCustomisation: 0x55,
		MainHand:           server.PlayerMainHandLeft,
		AllowsListing:      true,
	}
	if err := cfgHandler.handleConfiguration(protocol.Packet{
		ID:   protocol.ConfigClientInformation,
		Data: server.EncodeClientInformationPacket(cfgInfo),
	}); err != nil {
		t.Fatalf("handleConfiguration(ConfigClientInformation): %v", err)
	}
	if !cfgHandler.hasClientInfo || cfgHandler.clientInfo.Language != "fr_fr" || cfgHandler.clientInfo.MainHand != server.PlayerMainHandLeft {
		t.Fatalf("expected clientInfo stored directly on handler, got has=%v info=%+v", cfgHandler.hasClientInfo, cfgHandler.clientInfo)
	}

	// 2. Client sends ConfigClientInformation, enters Play, and sends PlayClientInformation.
	playRec := &recordingConn{}
	ctx, cancel := context.WithCancel(context.Background())
	h := &handler{
		conn: NewConn(playRec),
		srv:  srv,
		log:  slog.Default(),
		ctx:  ctx,
	}
	h.conn.Profile = server.Profile{Name: "SignAndInfoTester", UUID: server.OfflineUUID("SignAndInfoTester")}
	h.conn.SetState(protocol.StateConfiguration)
	if err := h.handleConfiguration(protocol.Packet{
		ID:   protocol.ConfigClientInformation,
		Data: server.EncodeClientInformationPacket(cfgInfo),
	}); err != nil {
		cancel()
		t.Fatalf("ConfigClientInformation: %v", err)
	}
	h.conn.SetState(protocol.StatePlay)
	if err := h.beginPlay(); err != nil {
		cancel()
		t.Fatalf("beginPlay: %v", err)
	}
	defer func() {
		cancel()
		srv.UnregisterPlayer(h.session)
	}()

	if h.hasClientInfo {
		t.Fatal("expected h.hasClientInfo to be cleared after beginPlay consumes it")
	}
	gotInfo := srv.PlayerClientInformation(h.session)
	if gotInfo.Language != "fr_fr" || gotInfo.MainHand != server.PlayerMainHandLeft || gotInfo.ModelCustomisation != 0x55 {
		t.Fatalf("PlayerClientInformation after beginPlay = %+v, want fr_fr/left/0x55", gotInfo)
	}

	updatedInfo := cfgInfo
	updatedInfo.Language = "de_de"
	updatedInfo.MainHand = server.PlayerMainHandRight
	if err := h.handlePlay(protocol.Packet{
		ID:   protocol.PlayClientInformation,
		Data: server.EncodeClientInformationPacket(updatedInfo),
	}); err != nil {
		t.Fatalf("PlayClientInformation: %v", err)
	}
	gotUpdated := srv.PlayerClientInformation(h.session)
	if gotUpdated.Language != "de_de" || gotUpdated.MainHand != server.PlayerMainHandRight {
		t.Fatalf("PlayerClientInformation after PlayClientInformation = %+v, want de_de/right", gotUpdated)
	}

	// 3. Protocol 0x3c (PlaySetTestBlockSB) must NOT route to HandleSignUpdatePacket;
	//    only 0x3d (PlaySignUpdate) updates signs.
	sx, sy, sz := 10, world.FlatSurfaceY+1, 10
	signState, ok := world.BlockStateByName("minecraft:oak_sign", nil)
	if !ok {
		t.Fatal("failed to resolve minecraft:oak_sign")
	}
	srv.Chunks().SetBlock(sx, sy, sz, signState)
	srv.OnSignPlaced(h.session, sx, sy, sz, true)

	// Send a malformed/non-sign payload as PlaySetTestBlockSB (0x3c) -> must be ignored cleanly (nil error).
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySetTestBlockSB, Data: []byte{0x01, 0x02}}); err != nil {
		t.Fatalf("PlaySetTestBlockSB (0x3c) returned error %v, want nil", err)
	}
	// Even sending valid sign-update bytes under 0x3c must NOT edit the sign.
	fakeSignUpdate := server.EncodeSignUpdatePacket(sx, sy, sz, true, [4]string{"WRONG", "ID", "0x3c", ""})
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySetTestBlockSB, Data: fakeSignUpdate}); err != nil {
		t.Fatalf("PlaySetTestBlockSB (0x3c) with sign payload returned error %v, want nil", err)
	}
	signAfter3c, ok := srv.GetSignAt(world.DimensionOverworld, sx, sy, sz)
	if !ok {
		t.Fatal("expected sign at (10, surface+1, 10)")
	}
	if signAfter3c.FrontText.PlainLines() != [4]string{"", "", "", ""} {
		t.Fatalf("0x3c (PlaySetTestBlockSB) erroneously modified sign text: %+v", signAfter3c.FrontText.PlainLines())
	}

	// Now send PlaySignUpdate (0x3d) -> MUST update the sign.
	realSignUpdate := server.EncodeSignUpdatePacket(sx, sy, sz, true, [4]string{"Hello", "Sign", "0x3d", "OK"})
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySignUpdate, Data: realSignUpdate}); err != nil {
		t.Fatalf("PlaySignUpdate (0x3d): %v", err)
	}
	signAfter3d, ok := srv.GetSignAt(world.DimensionOverworld, sx, sy, sz)
	if !ok || signAfter3d.FrontText.PlainLines() != [4]string{"Hello", "Sign", "0x3d", "OK"} {
		t.Fatalf("sign text after PlaySignUpdate (0x3d) = %+v (ok=%v), want [Hello Sign 0x3d OK]", signAfter3d.FrontText.PlainLines(), ok)
	}
}
