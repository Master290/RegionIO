package network

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func newInteractivePlayHandler(t *testing.T, srv *server.Server, name string, op bool, gm uint8) (*handler, *recordingConn) {
	t.Helper()
	rec := &recordingConn{}
	ctx, cancel := context.WithCancel(context.Background())
	h := &handler{
		conn: NewConn(rec),
		srv:  srv,
		log:  slog.Default(),
		ctx:  ctx,
	}
	prof := server.Profile{Name: name, UUID: server.OfflineUUID(name)}
	if op {
		if err := srv.GrantOp(prof); err != nil {
			cancel()
			t.Fatalf("GrantOp(%s): %v", name, err)
		}
	}
	h.conn.Profile = prof
	h.conn.SetState(protocol.StatePlay)
	sess, err := srv.RegisterPlayer(prof, h.conn.Send)
	if err != nil {
		cancel()
		t.Fatalf("RegisterPlayer(%s): %v", name, err)
	}
	h.session = sess
	if err := srv.SetPlayerGameMode(h.session, gm); err != nil {
		cancel()
		t.Fatalf("SetPlayerGameMode(%s): %v", name, err)
	}
	_ = rec.take(t) // clear initial join/gamemode packets
	t.Cleanup(func() {
		cancel()
		srv.UnregisterPlayer(h.session)
	})
	return h, rec
}

func TestVanilla2612InteractiveDialogCustomClickActionDispatch(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	opH, opRec := newInteractivePlayHandler(t, srv, "ClickOp", true, server.GameModeCreative)
	userH, _ := newInteractivePlayHandler(t, srv, "ClickUser", false, server.GameModeSurvival)

	var callbackChoice string
	srv.RegisterCustomClickActionHandler("my_pack:choose_role", func(s *server.PlayerSession, payload nbt.Tag) {
		if comp, ok := payload.(*nbt.Compound); ok {
			if raw, exists := comp.Get("role"); exists {
				if str, ok := raw.(nbt.String); ok {
					callbackChoice = string(str)
				}
			}
		}
	})

	// 1. Custom click action via PlayCustomClickActionSB (0x44) invokes handler & closes dialog.
	srv.SetPlayerActiveDialog(opH.session, "minecraft:quick_actions")
	pktBytes, err := server.EncodeCustomClickActionPacket("my_pack:choose_role", nbt.NewCompound().
		Set("role", nbt.String("builder")).
		Set("close", nbt.Byte(1)))
	if err != nil {
		t.Fatalf("EncodeCustomClickActionPacket: %v", err)
	}
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlayCustomClickActionSB, Data: pktBytes}); err != nil {
		t.Fatalf("handlePlay(PlayCustomClickActionSB): %v", err)
	}
	if callbackChoice != "builder" {
		t.Fatalf("callbackChoice = %q, want builder", callbackChoice)
	}
	if _, open := srv.PlayerActiveDialog(opH.session); open {
		t.Fatal("expected active dialog cleared on close=1")
	}
	sawClear := false
	for _, p := range opRec.take(t) {
		if p.ID == protocol.PlayClearDialog {
			sawClear = true
			break
		}
	}
	if !sawClear {
		t.Fatal("expected PlayClearDialog (0x8b) sent to client")
	}

	// 2. Built-in minecraft:run_command via PlayCustomClickActionSB: non-op denied, op executes /time set noon!
	srv.SetWorldTime(100, 0)
	cmdBytes, err := server.EncodeCustomClickActionPacket("minecraft:run_command", nbt.NewCompound().
		Set("command", nbt.String("/time set noon")))
	if err != nil {
		t.Fatalf("EncodeCustomClickActionPacket(cmd): %v", err)
	}
	if err := userH.handlePlay(protocol.Packet{ID: protocol.PlayCustomClickActionSB, Data: cmdBytes}); err != nil {
		t.Fatalf("handlePlay(non-op run_command): %v", err)
	}
	if _, tod := srv.WorldTime(); tod != 0 {
		t.Fatalf("non-op dialog command mutated time of day to %d, want 0", tod)
	}
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlayCustomClickActionSB, Data: cmdBytes}); err != nil {
		t.Fatalf("handlePlay(op run_command): %v", err)
	}
	if _, tod := srv.WorldTime(); tod != 6000 {
		t.Fatalf("op dialog command time of day = %d, want 6000 (noon)", tod)
	}
}

func TestVanilla2612InteractiveGameTestPacketsAndCommand(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	opH, opRec := newInteractivePlayHandler(t, srv, "GameTestOp", true, server.GameModeCreative)
	nonOpH, _ := newInteractivePlayHandler(t, srv, "GameTestUser", false, server.GameModeCreative)

	dim := world.DimensionOverworld
	y := world.FlatSurfaceY + 1

	// Place minecraft:test_instance_block and minecraft:test_block in the world.
	instState, ok := world.BlockStateByName("minecraft:test_instance_block", nil)
	if !ok {
		t.Fatal("missing minecraft:test_instance_block")
	}
	tbState, ok := world.BlockStateByName("minecraft:test_block", map[string]string{"mode": "start"})
	if !ok {
		t.Fatal("missing minecraft:test_block")
	}
	srv.Chunks().SetBlock(20, y, 20, instState)
	srv.Chunks().SetBlock(21, y+1, 21, tbState)
	srv.Chunks().SetBlock(22, y+1, 21, tbState)

	// 1. Non-op PlaySetTestBlockSB must be ignored cleanly.
	setTBBytes := server.EncodeSetTestBlockPacket(server.SetTestBlockPacket{
		X: 22, Y: y + 1, Z: 21, Mode: server.TestBlockModeAccept, Message: "ready",
	})
	if err := nonOpH.handlePlay(protocol.Packet{ID: protocol.PlaySetTestBlockSB, Data: setTBBytes}); err != nil {
		t.Fatalf("non-op PlaySetTestBlockSB: %v", err)
	}
	if tb, _ := srv.TestBlockAt(dim, 22, y+1, 21); tb.Mode != server.TestBlockModeStart {
		t.Fatalf("non-op mutated test_block mode to %q", tb.Mode)
	}

	// 2. Creative-op PlaySetTestBlockSB updates mode & message and block state property!
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlaySetTestBlockSB, Data: setTBBytes}); err != nil {
		t.Fatalf("op PlaySetTestBlockSB: %v", err)
	}
	tb, ok := srv.TestBlockAt(dim, 22, y+1, 21)
	if !ok || tb.Mode != server.TestBlockModeAccept || tb.Message != "ready" {
		t.Fatalf("TestBlockAt after PlaySetTestBlockSB = (%+v, %v), want accept/ready", tb, ok)
	}
	if name, props, ok := world.BlockStateProperties(srv.Chunks().GetBlock(22, y+1, 21)); !ok || name != "minecraft:test_block" || props["mode"] != "accept" {
		t.Fatalf("world block state = %s %v, want test_block[mode=accept]", name, props)
	}

	// 3. Creative-op PlayTestInstanceBlockActionSB: SET -> RUN -> QUERY.
	setInstBytes := server.EncodeTestInstanceBlockActionPacket(server.TestInstanceBlockActionPacket{
		X: 20, Y: y, Z: 20,
		Action: server.TestInstanceActionSet,
		Data: server.TestInstanceBlockEntityData{
			TestID:   "minecraft:wire_suite",
			SizeX:    5,
			SizeY:    4,
			SizeZ:    5,
			Rotation: world.StructureRotationNone,
		},
	})
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlayTestInstanceBlockActionSB, Data: setInstBytes}); err != nil {
		t.Fatalf("PlayTestInstanceBlockActionSB(SET): %v", err)
	}

	runInstBytes := server.EncodeTestInstanceBlockActionPacket(server.TestInstanceBlockActionPacket{
		X: 20, Y: y, Z: 20,
		Action: server.TestInstanceActionRun,
	})
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlayTestInstanceBlockActionSB, Data: runInstBytes}); err != nil {
		t.Fatalf("PlayTestInstanceBlockActionSB(RUN): %v", err)
	}
	ti, ok := srv.TestInstanceBlockAt(dim, 20, y, 20)
	if !ok || !ti.Passed() {
		t.Fatalf("TestInstanceBlockAt after RUN = (%+v, %v), want Passed=true", ti, ok)
	}
	sawPassedStatus := false
	for _, p := range opRec.take(t) {
		if p.ID == protocol.PlayTestInstanceBlockStatus {
			if txt, sz, decErr := server.DecodeTestInstanceBlockStatusPacket(p.Data); decErr == nil && txt == "Passed" && sz != nil && *sz == [3]int{5, 4, 5} {
				sawPassedStatus = true
			}
		}
	}
	if !sawPassedStatus {
		t.Fatal("expected PlayTestInstanceBlockStatus('Passed', 5x4x5) packet after RUN")
	}

	// 4. /test Brigadier command tree & subcommands (run, runall, pos, resetclosest, clearall, verify).
	fullLits, _ := decodeCommandTreeRootLiterals(t, EncodeCommandsPacket())
	if !fullLits["test"] {
		t.Fatal("DefaultCommandTree missing /test literal")
	}
	nonOpLits, _ := decodeCommandTreeRootLiterals(t, EncodeCommandsPacketForPermission(false))
	if nonOpLits["test"] {
		t.Fatal("non-op command tree leaked admin command /test")
	}

	// Non-op denied.
	if reply := ExecuteCommand(srv, nonOpH.session, "/test runall"); !strings.Contains(reply, "permission") {
		t.Fatalf("non-op /test runall = %q, want permission error", reply)
	}

	if err := srv.TeleportPlayer(opH.session, 23.5, float64(y+1), 22.5, 0, 0); err != nil {
		t.Fatalf("TeleportPlayer: %v", err)
	}

	if reply := ExecuteCommand(srv, opH.session, "/test pos checkPos"); !strings.Contains(reply, "checkPos = (3, 1, 2)") {
		t.Fatalf("/test pos = %q, want relative (3, 1, 2)", reply)
	}
	if reply := ExecuteCommand(srv, opH.session, "/test run minecraft:wire_suite"); !strings.Contains(reply, "Passed 1/1") {
		t.Fatalf("/test run = %q, want Passed 1/1", reply)
	}
	if reply := ExecuteCommand(srv, opH.session, "/test runall"); !strings.Contains(reply, "All 1 tests passed") {
		t.Fatalf("/test runall = %q, want All 1 tests passed", reply)
	}
	if reply := ExecuteCommand(srv, opH.session, "/test verify minecraft:wire_suite"); !strings.Contains(reply, "Verified minecraft:wire_suite") {
		t.Fatalf("/test verify = %q, want Verified", reply)
	}
	if reply := ExecuteCommand(srv, opH.session, "/test resetclosest"); !strings.Contains(reply, "Reset test instance") {
		t.Fatalf("/test resetclosest = %q, want Reset test instance", reply)
	}
	if tiAfterReset, _ := srv.TestInstanceBlockAt(dim, 20, y, 20); tiAfterReset.Status != server.TestInstanceStatusCleared {
		t.Fatalf("status after /test resetclosest = %q, want cleared", tiAfterReset.Status)
	}
	if reply := ExecuteCommand(srv, opH.session, "/test clearall 64"); !strings.Contains(reply, "Cleared 1") {
		t.Fatalf("/test clearall = %q, want Cleared 1", reply)
	}
}

func TestVanilla2612InteractiveDebugSubscriptionDispatch(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	opH, opRec := newInteractivePlayHandler(t, srv, "DebugWireOp", true, server.GameModeCreative)
	nonOpH, nonOpRec := newInteractivePlayHandler(t, srv, "DebugWireUser", false, server.GameModeSurvival)

	dim := world.DimensionOverworld
	y := world.FlatSurfaceY + 1
	srv.SetPOI(dim, world.POIRecord{X: 3, Y: int32(y), Z: 4, Type: "minecraft:librarian", FreeTickets: 1})
	srv.AddChunkTicket(dim, 0, 0, server.TicketTypeForced, server.TicketLevelForced, 100)

	reqBytes := server.EncodeDebugSubscriptionRequestPacket([]int32{
		server.DebugSubPOIs,
		server.DebugSubChunkTickets,
	})

	// Non-op ignored.
	if err := nonOpH.handlePlay(protocol.Packet{ID: protocol.PlayDebugSubscriptionRequestSB, Data: reqBytes}); err != nil {
		t.Fatalf("non-op PlayDebugSubscriptionRequestSB: %v", err)
	}
	if subs := srv.PlayerDebugSubscriptions(nonOpH.session); len(subs) != 0 {
		t.Fatalf("non-op debug subscriptions = %v, want empty", subs)
	}
	for _, p := range nonOpRec.take(t) {
		if p.ID == server.PlayDebugEventCB {
			t.Fatal("non-op should not receive PlayDebugEventCB")
		}
	}

	// Op subscribes and immediately receives structured PlayDebugEventCB (0x1d) packets!
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlayDebugSubscriptionRequestSB, Data: reqBytes}); err != nil {
		t.Fatalf("op PlayDebugSubscriptionRequestSB: %v", err)
	}
	subs := srv.PlayerDebugSubscriptions(opH.session)
	if len(subs) != 2 || subs[0] != server.DebugSubPOIs || subs[1] != server.DebugSubChunkTickets {
		t.Fatalf("op subscriptions = %v, want [8 16]", subs)
	}
	gotPOIEvent := false
	gotTicketEvent := false
	for _, p := range opRec.take(t) {
		if p.ID != server.PlayDebugEventCB {
			continue
		}
		subID, payload, decErr := server.DecodeDebugEventPacket(p.Data)
		if decErr != nil {
			t.Fatalf("DecodeDebugEventPacket: %v", decErr)
		}
		switch subID {
		case server.DebugSubPOIs:
			pois, err := server.DecodeDebugPOIsPayload(payload)
			if err != nil || len(pois) != 1 || pois[0].Type != "minecraft:librarian" {
				t.Fatalf("DecodeDebugPOIsPayload = (%+v, %v)", pois, err)
			}
			gotPOIEvent = true
		case server.DebugSubChunkTickets:
			tks, err := server.DecodeDebugChunkTicketsPayload(payload)
			if err != nil || len(tks) == 0 {
				t.Fatalf("DecodeDebugChunkTicketsPayload = (%+v, %v)", tks, err)
			}
			gotTicketEvent = true
		}
	}
	if !gotPOIEvent || !gotTicketEvent {
		t.Fatalf("expected POI (%v) and ChunkTicket (%v) PlayDebugEventCB packets", gotPOIEvent, gotTicketEvent)
	}
}
