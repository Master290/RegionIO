package server

import (
	"strings"
	"sync"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

func newInteractiveTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv
}

type interactiveCapturedPacket struct {
	id   int32
	body []byte
}

func registerInteractiveTestPlayer(t *testing.T, srv *Server, name string, op bool, gm uint8) (*PlayerSession, *[]interactiveCapturedPacket, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var pkts []interactiveCapturedPacket
	prof := Profile{Name: name, UUID: OfflineUUID(name)}
	if op {
		if err := srv.GrantOp(prof); err != nil {
			t.Fatalf("GrantOp(%s): %v", name, err)
		}
	}
	sess, err := srv.RegisterPlayer(prof, func(id int32, body []byte) error {
		mu.Lock()
		pkts = append(pkts, interactiveCapturedPacket{id: id, body: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer(%s): %v", name, err)
	}
	if err := srv.SetPlayerGameMode(sess, gm); err != nil {
		t.Fatalf("SetPlayerGameMode(%s): %v", name, err)
	}
	t.Cleanup(func() { srv.UnregisterPlayer(sess) })
	return sess, &pkts, &mu
}

func TestDialogCustomClickActionWireAndDispatch(t *testing.T) {
	// 1. Wire round-trip: nil payload (TAG_End), compound payload, string payload, byte payload.
	nilBytes, err := EncodeCustomClickActionPacket("minecraft:confirm", nil)
	if err != nil {
		t.Fatalf("EncodeCustomClickActionPacket(nil): %v", err)
	}
	gotNil, err := DecodeCustomClickActionPacket(protocol.NewReader(nilBytes))
	if err != nil {
		t.Fatalf("DecodeCustomClickActionPacket(nil): %v", err)
	}
	if gotNil.ID != "minecraft:confirm" || gotNil.Payload != nil {
		t.Fatalf("got %+v, want id=minecraft:confirm payload=nil", gotNil)
	}

	comp := nbt.NewCompound().
		Set("choice", nbt.String("warrior")).
		Set("tier", nbt.Int(3)).
		Set("close", nbt.Byte(1))
	compBytes, err := EncodeCustomClickActionPacket("custom_pack:select_kit", comp)
	if err != nil {
		t.Fatalf("EncodeCustomClickActionPacket(comp): %v", err)
	}
	gotComp, err := DecodeCustomClickActionPacket(protocol.NewReader(compBytes))
	if err != nil {
		t.Fatalf("DecodeCustomClickActionPacket(comp): %v", err)
	}
	if gotComp.ID != "custom_pack:select_kit" {
		t.Fatalf("id = %q, want custom_pack:select_kit", gotComp.ID)
	}
	decComp, ok := gotComp.Payload.(*nbt.Compound)
	if !ok {
		t.Fatalf("payload type = %T, want *nbt.Compound", gotComp.Payload)
	}
	if raw, exists := decComp.Get("choice"); !exists || raw != nbt.String("warrior") {
		t.Fatalf("choice = %v (exists=%v), want warrior", raw, exists)
	}

	// Single Byte tag payload (2 bytes: 0x01, 0x2a).
	bytePkt, err := EncodeCustomClickActionPacket("my:flag", nbt.Byte(42))
	if err != nil {
		t.Fatalf("EncodeCustomClickActionPacket(byte): %v", err)
	}
	gotByte, err := DecodeCustomClickActionPacket(protocol.NewReader(bytePkt))
	if err != nil || gotByte.Payload != nbt.Byte(42) {
		t.Fatalf("byte payload = (%+v, %v), want Byte(42)", gotByte, err)
	}

	// Bool-prefixed optional nameless NBT compatibility (0x01 + compound).
	bw := protocol.NewWriter(32)
	bw.String("my:bool_opt")
	bw.Bool(true)
	bw.Raw(nbt.Marshal(nbt.NewCompound().Set("ok", nbt.Byte(1))))
	gotBoolOpt, err := DecodeCustomClickActionPacket(protocol.NewReader(bw.Bytes()))
	if err != nil {
		t.Fatalf("DecodeCustomClickActionPacket(bool-prefixed): %v", err)
	}
	if c, ok := gotBoolOpt.Payload.(*nbt.Compound); !ok || c == nil {
		t.Fatalf("bool-prefixed payload = %T, want *nbt.Compound", gotBoolOpt.Payload)
	}

	// Length-prefixed vanilla optional tag codec compatibility.
	nbtRaw := nbt.Marshal(nbt.String("hello"))
	lw := protocol.NewWriter(32)
	lw.String("my:len_pref")
	lw.VarInt(int32(len(nbtRaw)))
	lw.Raw(nbtRaw)
	gotLenPref, err := DecodeCustomClickActionPacket(protocol.NewReader(lw.Bytes()))
	if err != nil || gotLenPref.Payload != nbt.String("hello") {
		t.Fatalf("len-prefixed payload = (%+v, %v), want String(hello)", gotLenPref, err)
	}

	// Malformed payload must return an error.
	badW := protocol.NewWriter(16)
	badW.String("my:bad")
	badW.Raw([]byte{0x7f, 0x01, 0x02})
	if _, err := DecodeCustomClickActionPacket(protocol.NewReader(badW.Bytes())); err == nil {
		t.Fatal("expected error decoding invalid NBT tag id 0x7f")
	}

	// 2. Server handler registration, recording, built-in dialog close & authorized command callbacks.
	srv := newInteractiveTestServer(t)
	opSess, opPkts, opMu := registerInteractiveTestPlayer(t, srv, "DialogOp", true, GameModeCreative)
	userSess, userPkts, userMu := registerInteractiveTestPlayer(t, srv, "DialogUser", false, GameModeSurvival)

	var handlerCalled int
	var gotHandlerTag nbt.Tag
	srv.RegisterCustomClickActionHandler("custom_pack:select_kit", func(s *PlayerSession, tag nbt.Tag) {
		handlerCalled++
		gotHandlerTag = tag
	})

	srv.SetPlayerActiveDialog(opSess, "minecraft:server_links")
	if dlg, ok := srv.PlayerActiveDialog(opSess); !ok || dlg != "minecraft:server_links" {
		t.Fatalf("PlayerActiveDialog = (%q, %v), want minecraft:server_links", dlg, ok)
	}

	if err := srv.HandleCustomClickActionPacket(opSess, protocol.NewReader(compBytes)); err != nil {
		t.Fatalf("HandleCustomClickActionPacket: %v", err)
	}
	if handlerCalled != 1 || gotHandlerTag == nil {
		t.Fatalf("handlerCalled=%d gotHandlerTag=%v, want 1/non-nil", handlerCalled, gotHandlerTag)
	}
	if _, ok := srv.PlayerActiveDialog(opSess); ok {
		t.Fatal("expected close=1 flag to clear PlayerActiveDialog")
	}

	// Check PlayClearDialog (0x8b) was emitted.
	opMu.Lock()
	clearCount := 0
	for _, p := range *opPkts {
		if p.id == protocol.PlayClearDialog {
			clearCount++
		}
	}
	opMu.Unlock()
	if clearCount == 0 {
		t.Fatal("expected PlayClearDialog packet after close=1 custom click action")
	}

	// Recent actions recorded.
	recent := srv.RecentCustomClickActions(opSess)
	if len(recent) != 1 || recent[0].ID != "custom_pack:select_kit" {
		t.Fatalf("RecentCustomClickActions = %+v, want 1 entry for custom_pack:select_kit", recent)
	}

	// Built-in minecraft:run_command: non-op must be denied; op executes via command runner.
	var ranCmd string
	srv.SetCustomClickActionCommandRunner(func(s *PlayerSession, cmd string) string {
		ranCmd = cmd
		return "Executed: " + cmd
	})

	cmdPayload := nbt.NewCompound().Set("command", nbt.String("time set day")).Set("close", nbt.Byte(1))
	if err := srv.HandleCustomClickAction(userSess, CustomClickActionPacket{
		ID:      "minecraft:run_command",
		Payload: cmdPayload,
	}); err != nil {
		t.Fatalf("HandleCustomClickAction(non-op run_command): %v", err)
	}
	if ranCmd != "" {
		t.Fatalf("non-op should not execute dialog command, ran %q", ranCmd)
	}
	userMu.Lock()
	userChatCount := 0
	for _, p := range *userPkts {
		if p.id == protocol.PlaySystemChat {
			userChatCount++
		}
	}
	userMu.Unlock()
	if userChatCount == 0 {
		t.Fatal("expected permission feedback chat packet for denied non-op dialog command")
	}

	if err := srv.HandleCustomClickAction(opSess, CustomClickActionPacket{
		ID:      "minecraft:run_command",
		Payload: cmdPayload,
	}); err != nil {
		t.Fatalf("HandleCustomClickAction(op run_command): %v", err)
	}
	if ranCmd != "time set day" {
		t.Fatalf("ranCmd = %q, want %q", ranCmd, "time set day")
	}

	// Built-in minecraft:close_dialog clears active dialog and sends PlayClearDialog.
	srv.SetPlayerActiveDialog(userSess, "minecraft:custom_options")
	if err := srv.HandleCustomClickAction(userSess, CustomClickActionPacket{ID: "minecraft:close_dialog"}); err != nil {
		t.Fatalf("HandleCustomClickAction(close_dialog): %v", err)
	}
	if _, ok := srv.PlayerActiveDialog(userSess); ok {
		t.Fatal("expected minecraft:close_dialog to clear active dialog")
	}

	// Cleanup on UnregisterPlayer purges per-player click history.
	srv.UnregisterPlayer(opSess)
	if got := srv.RecentCustomClickActions(opSess); len(got) != 0 {
		t.Fatalf("expected RecentCustomClickActions cleared after UnregisterPlayer, got %d", len(got))
	}
}

func TestGameTestBlockStoreTriggerAndRun(t *testing.T) {
	// 1. Wire round-trips for PlaySetTestBlockSB & PlayTestInstanceBlockActionSB.
	stb := SetTestBlockPacket{X: 12, Y: 65, Z: -4, Mode: TestBlockModeFail, Message: "expected wool"}
	gotSTB, err := DecodeSetTestBlockPacket(protocol.NewReader(EncodeSetTestBlockPacket(stb)))
	if err != nil {
		t.Fatalf("DecodeSetTestBlockPacket: %v", err)
	}
	if gotSTB != stb {
		t.Fatalf("DecodeSetTestBlockPacket = %+v, want %+v", gotSTB, stb)
	}
	// Invalid mode ordinal 9 must error.
	badSTB := protocol.NewWriter(16)
	badSTB.Position(1, 64, 1)
	badSTB.VarInt(9)
	badSTB.String("bad")
	if _, err := DecodeSetTestBlockPacket(protocol.NewReader(badSTB.Bytes())); err == nil {
		t.Fatal("expected error for invalid test block mode 9")
	}

	tia := TestInstanceBlockActionPacket{
		X:      20,
		Y:      64,
		Z:      20,
		Action: TestInstanceActionRun,
		Data: TestInstanceBlockEntityData{
			X:              20,
			Y:              64,
			Z:              20,
			TestID:         "minecraft:redstone_check",
			SizeX:          5,
			SizeY:          4,
			SizeZ:          5,
			Rotation:       world.StructureRotationClockwise90,
			IgnoreEntities: true,
			Status:         TestInstanceStatusRunning,
			ErrorMessage:   "boom",
		},
	}
	gotTIA, err := DecodeTestInstanceBlockActionPacket(protocol.NewReader(EncodeTestInstanceBlockActionPacket(tia)))
	if err != nil {
		t.Fatalf("DecodeTestInstanceBlockActionPacket: %v", err)
	}
	if gotTIA.Action != tia.Action || gotTIA.Data.TestID != tia.Data.TestID ||
		gotTIA.Data.SizeX != 5 || gotTIA.Data.SizeY != 4 || gotTIA.Data.SizeZ != 5 ||
		gotTIA.Data.Rotation != world.StructureRotationClockwise90 ||
		!gotTIA.Data.IgnoreEntities || gotTIA.Data.Status != TestInstanceStatusRunning ||
		gotTIA.Data.ErrorMessage != "boom" {
		t.Fatalf("DecodeTestInstanceBlockActionPacket mismatch: got %+v, want %+v", gotTIA, tia)
	}

	// 2. Server GameTest block stores, permission checks, triggers, and runner.
	srv := newInteractiveTestServer(t)
	opCreative, opPkts, opMu := registerInteractiveTestPlayer(t, srv, "TestOp", true, GameModeCreative)
	opSurvival, _, _ := registerInteractiveTestPlayer(t, srv, "TestOpSurv", true, GameModeSurvival)
	nonOp, _, _ := registerInteractiveTestPlayer(t, srv, "TestNonOp", false, GameModeCreative)

	dim := world.DimensionOverworld
	y := world.FlatSurfaceY + 1

	// Place test_instance_block at (10, y, 10) covering 6x4x6.
	_, ok := srv.SetTestInstanceBlockAt(dim, 10, y, 10, TestInstanceBlockEntityData{
		TestID:   "minecraft:passing_test",
		SizeX:    6,
		SizeY:    4,
		SizeZ:    6,
		Rotation: world.StructureRotationNone,
		Status:   TestInstanceStatusCleared,
	})
	if !ok {
		t.Fatal("SetTestInstanceBlockAt failed")
	}

	// Place start, log, and accept test blocks inside the bounding box.
	if _, ok := srv.SetTestBlockAt(dim, 11, y+1, 11, TestBlockModeStart, "begin"); !ok {
		t.Fatal("SetTestBlockAt(start) failed")
	}
	if _, ok := srv.SetTestBlockAt(dim, 12, y+1, 11, TestBlockModeLog, "step 1 ok"); !ok {
		t.Fatal("SetTestBlockAt(log) failed")
	}
	if _, ok := srv.SetTestBlockAt(dim, 13, y+1, 11, TestBlockModeAccept, "all good"); !ok {
		t.Fatal("SetTestBlockAt(accept) failed")
	}

	// Permission gate on UpdateTestBlock: non-op and survival op must be rejected; creative op succeeds.
	if _, ok := srv.UpdateTestBlock(nonOp, dim, 12, y+1, 11, TestBlockModeFail, "hack"); ok {
		t.Fatal("non-op should not be able to UpdateTestBlock")
	}
	if _, ok := srv.UpdateTestBlock(opSurvival, dim, 12, y+1, 11, TestBlockModeFail, "surv"); ok {
		t.Fatal("survival op should not be able to UpdateTestBlock")
	}
	upd, ok := srv.UpdateTestBlock(opCreative, dim, 12, y+1, 11, TestBlockModeLog, "step 1 verified")
	if !ok || upd.Message != "step 1 verified" {
		t.Fatalf("creative op UpdateTestBlock = (%+v, %v), want message='step 1 verified'", upd, ok)
	}

	// RunTestInstanceAt should pass and collect logs.
	runRes, ok := srv.RunTestInstanceAt(dim, 10, y, 10)
	if !ok || !runRes.Passed || runRes.StartCount != 1 || runRes.LogCount != 1 || runRes.AcceptCount != 1 || runRes.FailCount != 0 {
		t.Fatalf("RunTestInstanceAt(pass) = (%+v, %v), want Passed=true counts 1/1/0/1", runRes, ok)
	}
	if len(runRes.Logs) < 2 {
		t.Fatalf("expected start+log messages in Logs, got %+v", runRes.Logs)
	}
	tiAfterPass, _ := srv.TestInstanceBlockAt(dim, 10, y, 10)
	if !tiAfterPass.Passed() || tiAfterPass.Failed() {
		t.Fatalf("TestInstanceBlockAt after pass = %+v", tiAfterPass)
	}

	// Save template, mutate a block inside bounds, add a fail block, run -> fail, then Reset restores template!
	stoneState, _ := world.BlockStateByName("minecraft:stone", nil)
	goldState, _ := world.BlockStateByName("minecraft:gold_block", nil)
	srv.Chunks().SetBlock(14, y+1, 14, stoneState)
	if !srv.SaveTestInstanceTemplateAt(dim, 10, y, 10) {
		t.Fatal("SaveTestInstanceTemplateAt failed")
	}
	srv.Chunks().SetBlock(14, y+1, 14, goldState)

	// Place a fail test_block and trigger it directly via TriggerTestBlockAt.
	_, _ = srv.SetTestBlockAt(dim, 14, y+1, 12, TestBlockModeFail, "signal missing")
	trigRes, ok := srv.TriggerTestBlockAt(dim, 14, y+1, 12)
	if !ok || !trigRes.HasInstance || trigRes.Mode != TestBlockModeFail {
		t.Fatalf("TriggerTestBlockAt(fail) = (%+v, %v)", trigRes, ok)
	}
	tiAfterFailTrig, _ := srv.TestInstanceBlockAt(dim, 10, y, 10)
	if !tiAfterFailTrig.Failed() || tiAfterFailTrig.ErrorMessage != "signal missing" {
		t.Fatalf("expected enclosing instance failed with 'signal missing', got %+v", tiAfterFailTrig)
	}

	// HandleTestInstanceBlockAction(RUN) emits PlayTestInstanceBlockStatus & PlayGameTestHighlightPos on failure.
	if err := srv.HandleTestInstanceBlockAction(opCreative, TestInstanceBlockActionPacket{
		X:      10,
		Y:      y,
		Z:      10,
		Action: TestInstanceActionRun,
	}); err != nil {
		t.Fatalf("HandleTestInstanceBlockAction(RUN): %v", err)
	}
	opMu.Lock()
	var sawStatus, sawHighlight bool
	for _, p := range *opPkts {
		if p.id == protocol.PlayTestInstanceBlockStatus {
			if txt, sz, decErr := DecodeTestInstanceBlockStatusPacket(p.body); decErr == nil && strings.Contains(txt, "signal missing") && sz != nil {
				sawStatus = true
			}
		}
		if p.id == protocol.PlayGameTestHighlightPos {
			sawHighlight = true
		}
	}
	opMu.Unlock()
	if !sawStatus || !sawHighlight {
		t.Fatalf("expected PlayTestInstanceBlockStatus (saw=%v) and PlayGameTestHighlightPos (saw=%v) on failed RUN", sawStatus, sawHighlight)
	}

	// Reset restores saved template block (stone) and clears error/status.
	resetTI, ok := srv.ResetTestInstanceAt(dim, 10, y, 10)
	if !ok || resetTI.Status != TestInstanceStatusCleared || resetTI.ErrorMessage != "" {
		t.Fatalf("ResetTestInstanceAt = (%+v, %v)", resetTI, ok)
	}
	if got := srv.Chunks().GetBlock(14, y+1, 14); got != stoneState {
		t.Fatalf("block at (14,%d,14) after reset = %d, want stone (%d)", y+1, got, stoneState)
	}
}

func TestDebugSubscriptionOverlaysAndCleanup(t *testing.T) {
	// 1. Wire round-trip (dedup + sort).
	rawReq := EncodeDebugSubscriptionRequestPacket([]int32{DebugSubRaids, DebugSubPOIs, DebugSubRaids, DebugSubBeeHives})
	decoded, err := DecodeDebugSubscriptionRequestPacket(protocol.NewReader(rawReq))
	if err != nil {
		t.Fatalf("DecodeDebugSubscriptionRequestPacket: %v", err)
	}
	want := []int32{DebugSubBeeHives, DebugSubPOIs, DebugSubRaids}
	if len(decoded) != len(want) {
		t.Fatalf("decoded = %v, want %v", decoded, want)
	}
	for i := range want {
		if decoded[i] != want[i] {
			t.Fatalf("decoded[%d] = %d, want %d", i, decoded[i], want[i])
		}
	}

	// Negative count must fail.
	bad := protocol.NewWriter(4)
	bad.VarInt(-1)
	if _, err := DecodeDebugSubscriptionRequestPacket(protocol.NewReader(bad.Bytes())); err == nil {
		t.Fatal("expected error for negative subscription count")
	}

	// 2. Op-gate & full 5-category debug overlay snapshot + PlayDebugEventCB wire decoding.
	srv := newInteractiveTestServer(t)
	opSess, opPkts, opMu := registerInteractiveTestPlayer(t, srv, "DebugOp", true, GameModeCreative)
	nonOp, nonOpPkts, nonOpMu := registerInteractiveTestPlayer(t, srv, "DebugNonOp", false, GameModeSurvival)

	dim := world.DimensionOverworld
	y := world.FlatSurfaceY + 1

	// Populate active POIs, chunk tickets, raids, beehives, and mob pathfinding!
	srv.SetPOI(dim, world.POIRecord{X: 5, Y: int32(y), Z: 5, Type: "minecraft:armorer", FreeTickets: 1})
	srv.AddChunkTicket(dim, 2, -1, TicketTypeForced, TicketLevelForced, 200)
	raid := srv.StartOrAbsorbRaid(dim, 32, float64(y), 32, 2, opSess)
	if raid == nil {
		t.Fatal("StartOrAbsorbRaid returned nil")
	}
	hiveState, _ := world.BlockStateByName("minecraft:beehive", map[string]string{"facing": "north", "honey_level": "3"})
	srv.Chunks().SetBlock(8, y, 8, hiveState)
	hive := srv.GetOrCreateBeehive(dim, 8, y, 8)
	if hive == nil {
		t.Fatal("GetOrCreateBeehive returned nil")
	}
	srv.SetBeehiveFlowerPos(dim, 8, y, 8, 9, y, 9)
	mobID := srv.Entities().Add(&world.Entity{
		TypeName:  MobTypeZombie,
		Dimension: dim,
		X:         10.5,
		Y:         float64(y),
		Z:         10.5,
	})
	srv.SetMobCachedPath(mobID, MobPath{
		Nodes:       []PathNode{{X: 10, Y: y, Z: 10}, {X: 11, Y: y, Z: 10}, {X: 12, Y: y, Z: 10}},
		Index:       1,
		TargetX:     12.5,
		TargetY:     float64(y),
		TargetZ:     10.5,
		ReachedGoal: false,
	})

	allSubs := []int32{DebugSubPOIs, DebugSubChunkTickets, DebugSubRaids, DebugSubBeeHives, DebugSubEntityPaths}

	// Non-op request must be ignored.
	if err := srv.HandleDebugSubscriptionRequest(nonOp, allSubs); err != nil {
		t.Fatalf("HandleDebugSubscriptionRequest(nonOp): %v", err)
	}
	if got := srv.PlayerDebugSubscriptions(nonOp); len(got) != 0 {
		t.Fatalf("non-op subscriptions = %v, want empty", got)
	}
	nonOpMu.Lock()
	for _, p := range *nonOpPkts {
		if p.id == PlayDebugEventCB {
			t.Fatal("non-op must not receive PlayDebugEventCB")
		}
	}
	nonOpMu.Unlock()

	// Op request activates subscriptions and emits structured PlayDebugEventCB packets.
	if err := srv.HandleDebugSubscriptionRequest(opSess, allSubs); err != nil {
		t.Fatalf("HandleDebugSubscriptionRequest(op): %v", err)
	}
	gotSubs := srv.PlayerDebugSubscriptions(opSess)
	if len(gotSubs) != len(allSubs) {
		t.Fatalf("PlayerDebugSubscriptions = %v, want %d entries", gotSubs, len(allSubs))
	}

	snap := srv.BuildDebugSubscriptionSnapshot(opSess)
	if len(snap.POIs) != 1 || snap.POIs[0].Type != "minecraft:armorer" {
		t.Fatalf("snap.POIs = %+v, want 1 armorer POI", snap.POIs)
	}
	if len(snap.ChunkTickets) == 0 {
		t.Fatalf("snap.ChunkTickets empty, want ticketed chunk (2,-1)")
	}
	if len(snap.Raids) != 1 || snap.Raids[0].ID != raid.ID {
		t.Fatalf("snap.Raids = %+v, want raid %d", snap.Raids, raid.ID)
	}
	if len(snap.Beehives) != 1 || snap.Beehives[0].HoneyLevel != 3 || !snap.Beehives[0].HasFlower {
		t.Fatalf("snap.Beehives = %+v, want 1 beehive with honey=3 and flower", snap.Beehives)
	}
	if len(snap.Paths) != 1 || snap.Paths[0].EntityID != mobID || len(snap.Paths[0].Waypoints) != 3 {
		t.Fatalf("snap.Paths = %+v, want 1 path with 3 waypoints", snap.Paths)
	}

	// Verify all 5 categories were emitted as PlayDebugEventCB (0x1d) and decode cleanly!
	opMu.Lock()
	seenEvents := make(map[int32]bool)
	for _, p := range *opPkts {
		if p.id != PlayDebugEventCB {
			continue
		}
		subID, payload, decErr := DecodeDebugEventPacket(p.body)
		if decErr != nil {
			t.Fatalf("DecodeDebugEventPacket: %v", decErr)
		}
		seenEvents[subID] = true
		switch subID {
		case DebugSubPOIs:
			pois, err := DecodeDebugPOIsPayload(payload)
			if err != nil || len(pois) != 1 {
				t.Fatalf("DecodeDebugPOIsPayload = (%+v, %v)", pois, err)
			}
		case DebugSubChunkTickets:
			tks, err := DecodeDebugChunkTicketsPayload(payload)
			if err != nil || len(tks) == 0 {
				t.Fatalf("DecodeDebugChunkTicketsPayload = (%+v, %v)", tks, err)
			}
		case DebugSubRaids:
			rds, err := DecodeDebugRaidsPayload(payload)
			if err != nil || len(rds) != 1 {
				t.Fatalf("DecodeDebugRaidsPayload = (%+v, %v)", rds, err)
			}
		case DebugSubBeeHives:
			hvs, err := DecodeDebugBeehivesPayload(payload)
			if err != nil || len(hvs) != 1 || hvs[0].HoneyLevel != 3 {
				t.Fatalf("DecodeDebugBeehivesPayload = (%+v, %v)", hvs, err)
			}
		case DebugSubEntityPaths:
			pts, err := DecodeDebugEntityPathsPayload(payload)
			if err != nil || len(pts) != 1 || len(pts[0].Waypoints) != 3 {
				t.Fatalf("DecodeDebugEntityPathsPayload = (%+v, %v)", pts, err)
			}
		}
	}
	opMu.Unlock()
	for _, wantID := range allSubs {
		if !seenEvents[wantID] {
			t.Errorf("missing PlayDebugEventCB for subscription %d (%s)", wantID, DebugSubscriptionName(wantID))
		}
	}

	// Cleanup on UnregisterPlayer purges subscriptions.
	srv.UnregisterPlayer(opSess)
	if got := srv.PlayerDebugSubscriptions(opSess); len(got) != 0 {
		t.Fatalf("expected subscriptions cleared after UnregisterPlayer, got %v", got)
	}
}

func TestDialogCustomClickGameTestDebugConcurrency(t *testing.T) {
	srv := newInteractiveTestServer(t)
	opSess, _, _ := registerInteractiveTestPlayer(t, srv, "RaceOp", true, GameModeCreative)
	dim := world.DimensionOverworld
	y := world.FlatSurfaceY + 1

	_, _ = srv.SetTestInstanceBlockAt(dim, 0, y, 0, TestInstanceBlockEntityData{
		TestID: "minecraft:race_test",
		SizeX:  4,
		SizeY:  4,
		SizeZ:  4,
	})
	_, _ = srv.SetTestBlockAt(dim, 1, y+1, 1, TestBlockModeAccept, "ok")

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				_ = srv.HandleCustomClickAction(opSess, CustomClickActionPacket{
					ID:      "my:ping",
					Payload: nbt.Int(int32(i)),
				})
				_ = srv.RecentCustomClickActions(opSess)
				_, _ = srv.RunTestInstanceAt(dim, 0, y, 0)
				_ = srv.HandleDebugSubscriptionRequest(opSess, []int32{DebugSubPOIs, DebugSubChunkTickets})
				_ = srv.BuildDebugSubscriptionSnapshot(opSess)
			}
		}(g)
	}
	wg.Wait()
}
