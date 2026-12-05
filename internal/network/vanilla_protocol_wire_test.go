package network

import (
	"context"
	"io"
	"log/slog"
	"math"
	"net"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func decodeCommandTreeRootLiterals(t *testing.T, payload []byte) (rootLiterals map[string]bool, customSuggestions map[string]string) {
	t.Helper()
	r := protocol.NewReader(payload)
	count, err := r.VarInt()
	if err != nil {
		t.Fatalf("read command node count: %v", err)
	}
	type parsedNode struct {
		flags        byte
		children     []int32
		name         string
		suggestionID string
	}
	nodes := make([]parsedNode, count)
	for i := int32(0); i < count; i++ {
		flags, err := r.ReadByte()
		if err != nil {
			t.Fatalf("node %d flags: %v", i, err)
		}
		childCount, err := r.VarInt()
		if err != nil {
			t.Fatalf("node %d childCount: %v", i, err)
		}
		children := make([]int32, childCount)
		for c := int32(0); c < childCount; c++ {
			idx, err := r.VarInt()
			if err != nil {
				t.Fatalf("node %d child %d: %v", i, c, err)
			}
			children[c] = idx
		}
		if flags&CommandFlagRedirect != 0 {
			if _, err := r.VarInt(); err != nil {
				t.Fatalf("node %d redirect: %v", i, err)
			}
		}
		var name, sugg string
		switch flags & CommandNodeTypeMask {
		case CommandNodeLiteral:
			name, err = r.String()
			if err != nil {
				t.Fatalf("node %d literal name: %v", i, err)
			}
		case CommandNodeArgument:
			name, err = r.String()
			if err != nil {
				t.Fatalf("node %d arg name: %v", i, err)
			}
			parserID, err := r.VarInt()
			if err != nil {
				t.Fatalf("node %d parserID: %v", i, err)
			}
			switch parserID {
			case ArgParserEntity:
				if _, err := r.ReadByte(); err != nil {
					t.Fatalf("node %d entity flags: %v", i, err)
				}
			case ArgParserTime:
				if _, err := r.Int32(); err != nil {
					t.Fatalf("node %d time min: %v", i, err)
				}
			case ArgParserString:
				if _, err := r.VarInt(); err != nil {
					t.Fatalf("node %d string mode: %v", i, err)
				}
			case ArgParserVec3, ArgParserRotation, ArgParserGameMode:
			default:
				t.Fatalf("node %d unexpected parserID %d", i, parserID)
			}
			if flags&CommandFlagCustomSuggestions != 0 {
				sugg, err = r.String()
				if err != nil {
					t.Fatalf("node %d suggestionID: %v", i, err)
				}
			}
		}
		nodes[i] = parsedNode{flags: flags, children: children, name: name, suggestionID: sugg}
	}
	rootIdx, err := r.VarInt()
	if err != nil {
		t.Fatalf("read rootIdx: %v", err)
	}
	if rootIdx < 0 || rootIdx >= count {
		t.Fatalf("rootIdx %d out of range [0,%d)", rootIdx, count)
	}
	if r.Remaining() != 0 {
		t.Fatalf("command tree left %d unread bytes", r.Remaining())
	}
	rootLiterals = make(map[string]bool)
	customSuggestions = make(map[string]string)
	for _, childIdx := range nodes[rootIdx].children {
		lit := nodes[childIdx]
		rootLiterals[lit.name] = true
		for _, argIdx := range lit.children {
			arg := nodes[argIdx]
			if arg.flags&CommandFlagCustomSuggestions != 0 {
				customSuggestions[lit.name] = arg.suggestionID
			}
		}
	}
	return rootLiterals, customSuggestions
}

func TestPlayUseItemSingleProjectileAndPostValidationDragonBreath(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	var sent []protocol.Packet
	session, err := srv.RegisterPlayer(server.Profile{Name: "Thrower", UUID: server.OfflineUUID("Thrower")}, func(id int32, body []byte) error {
		cp := append([]byte(nil), body...)
		sent = append(sent, protocol.Packet{ID: id, Data: cp})
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(session, server.GameModeSurvival)
	srv.SetPlayerTransform(session, 10.5, 65, 10.5, 0, 0, true)

	clientRaw, serverRaw := net.Pipe()
	defer clientRaw.Close()
	defer serverRaw.Close()
	clientConn := NewConn(clientRaw)
	serverConn := NewConn(serverRaw)
	clientConn.SetState(protocol.StatePlay)
	serverConn.SetState(protocol.StatePlay)
	serverConn.Profile = session.Profile

	h := &handler{
		conn:    serverConn,
		srv:     srv,
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		ctx:     context.Background(),
		session: session,
	}

	// 1. Throwing a snowball must consume EXACTLY 1 snowball (not 2) and send PlayBlockChangedAck.
	slot := session.HeldInventorySlot()
	session.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:snowball", 16))
	h.syncHotbarFromSession()

	useW := protocol.NewWriter(16)
	useW.VarInt(server.HandMain)
	useW.VarInt(77) // sequence
	useW.Float32(0) // yaw
	useW.Float32(0) // pitch

	ackDone := make(chan protocol.Packet, 1)
	go func() {
		_ = clientRaw.SetReadDeadline(time.Now().Add(2 * time.Second))
		p, _ := clientConn.ReadPacket()
		ackDone <- p
	}()

	if err := h.handlePlay(protocol.Packet{ID: server.PlayUseItemSB, Data: useW.Bytes()}); err != nil {
		t.Fatalf("handlePlay(PlayUseItemSB snowball): %v", err)
	}
	_ = serverConn.Flush()
	ackPkt := <-ackDone
	if ackPkt.ID != protocol.PlayBlockChangedAck {
		t.Fatalf("expected PlayBlockChangedAck (%#x), got %#x", protocol.PlayBlockChangedAck, ackPkt.ID)
	}
	if seq, err := ackPkt.Body().VarInt(); err != nil || seq != 77 {
		t.Fatalf("ack seq = (%d, %v), want (77, nil)", seq, err)
	}
	if got := session.InventorySlot(slot).Count; got != 15 {
		t.Fatalf("snowball count after 1 PlayUseItemSB = %d, want 15 (must not double-fire)", got)
	}

	// 2. Invalid PlayUseItemSB (NaN yaw) must fail BEFORE TryCollectDragonBreath runs.
	srv.SpawnDragonBreathCloud(world.DimensionOverworld, 10.5, 65, 10.5, 0)
	session.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:glass_bottle", 4))
	h.syncHotbarFromSession()

	badW := protocol.NewWriter(16)
	badW.VarInt(server.HandMain)
	badW.VarInt(78)
	badW.Float32(float32(math.NaN()))
	badW.Float32(0)
	if err := h.handlePlay(protocol.Packet{ID: server.PlayUseItemSB, Data: badW.Bytes()}); err == nil {
		t.Fatal("expected error for NaN yaw in PlayUseItemSB")
	}
	if got := session.InventorySlot(slot); got.ResolvedID() != "minecraft:glass_bottle" || got.Count != 4 {
		t.Fatalf("invalid PlayUseItemSB mutated glass_bottle slot to %+v (TryCollectDragonBreath ran pre-validation!)", got)
	}

	// 3. Valid PlayUseItemSB collects Dragon's Breath and acks seq=79.
	goodW := protocol.NewWriter(16)
	goodW.VarInt(server.HandMain)
	goodW.VarInt(79)
	goodW.Float32(0)
	goodW.Float32(0)
	go func() {
		_ = clientRaw.SetReadDeadline(time.Now().Add(2 * time.Second))
		p, _ := clientConn.ReadPacket()
		ackDone <- p
	}()
	if err := h.handlePlay(protocol.Packet{ID: server.PlayUseItemSB, Data: goodW.Bytes()}); err != nil {
		t.Fatalf("handlePlay(valid dragon breath): %v", err)
	}
	_ = serverConn.Flush()
	ackPkt = <-ackDone
	if ackPkt.ID != protocol.PlayBlockChangedAck {
		t.Fatalf("expected PlayBlockChangedAck for dragon breath, got %#x", ackPkt.ID)
	}
	if got := session.InventorySlot(slot).Count; got != 3 {
		t.Fatalf("glass_bottle count after valid dragon breath = %d, want 3", got)
	}
	_ = sent
}

func TestCrafterSlotStateChangedValidationEnforced(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	session, err := srv.RegisterPlayer(server.Profile{Name: "CrafterTester", UUID: server.OfflineUUID("CrafterTester")}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(session, 10.5, 65, 10.5, 0, 0, true)
	st, ok := world.BlockStateByName("minecraft:crafter", map[string]string{"crafting": "false", "orientation": "north_up", "triggered": "false"})
	if !ok {
		t.Fatal("missing minecraft:crafter")
	}
	srv.Chunks().SetBlock(11, 65, 10, st)
	cid, err := srv.OpenCrafter(session, 11, 65, 10)
	if err != nil || cid <= 0 {
		t.Fatalf("OpenCrafter: cid=%d err=%v", cid, err)
	}
	// Put an item in slot 0; leave slot 1 empty.
	srv.SetCrafterSlot(world.DimensionOverworld, 11, 65, 10, 0, world.NewNamedItemStack("minecraft:oak_planks", 1), server.ItemMeta{})

	h := &handler{srv: srv, session: session, log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	// Attempt to disable occupied slot 0 via PlayContainerSlotStateChanged -> must be REJECTED.
	w0 := protocol.NewWriter(12)
	w0.VarInt(0)   // slot 0 (occupied)
	w0.VarInt(cid) // containerID
	w0.Bool(false) // disable
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayContainerSlotStateChanged, Data: w0.Bytes()}); err != nil {
		t.Fatalf("handlePlay(crafter slot 0): %v", err)
	}
	cr, ok := srv.GetCrafterAt(world.DimensionOverworld, 11, 65, 10)
	if !ok || cr == nil {
		t.Fatal("GetCrafterAt returned nil")
	}
	if cr.Disabled[0] {
		t.Fatal("occupied crafter slot 0 was disabled (validation bypassed!)")
	}

	// Disable empty slot 1 -> must succeed.
	w1 := protocol.NewWriter(12)
	w1.VarInt(1)   // slot 1 (empty)
	w1.VarInt(cid) // containerID
	w1.Bool(false) // disable
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayContainerSlotStateChanged, Data: w1.Bytes()}); err != nil {
		t.Fatalf("handlePlay(crafter slot 1): %v", err)
	}
	cr, _ = srv.GetCrafterAt(world.DimensionOverworld, 11, 65, 10)
	if !cr.Disabled[1] {
		t.Fatal("empty crafter slot 1 was not disabled")
	}
}

func TestCommandStructureJigsawPacketDispatchAndCustomDispatcher(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	opProf := server.Profile{Name: "OpAdmin", UUID: server.OfflineUUID("OpAdmin")}
	nonOpProf := server.Profile{Name: "Guest", UUID: server.OfflineUUID("Guest")}
	_ = srv.GrantOp(opProf)

	opSess, err := srv.RegisterPlayer(opProf, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer op: %v", err)
	}
	guestSess, err := srv.RegisterPlayer(nonOpProf, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer guest: %v", err)
	}
	_ = srv.SetPlayerGameMode(opSess, server.GameModeCreative)
	_ = srv.SetPlayerGameMode(guestSess, server.GameModeCreative)
	srv.SetPlayerTransform(opSess, 10.5, 65, 10.5, 0, 0, true)
	srv.SetPlayerTransform(guestSess, 12.5, 65, 12.5, 0, 0, true)

	opH := &handler{srv: srv, session: opSess, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	guestH := &handler{srv: srv, session: guestSess, log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	// 1. Place command block and configure via PlaySetCommandBlockSB (0x36).
	cbX, cbY, cbZ := 10, 65, 11
	if _, _, ok := srv.PlaceCommandBlock(world.DimensionOverworld, cbX, cbY, cbZ, "minecraft:command_block", "north"); !ok {
		t.Fatal("PlaceCommandBlock failed")
	}
	cbW := protocol.NewWriter(64)
	cbW.Position(cbX, cbY, cbZ)
	cbW.String("tp Guest 20 70 20")
	cbW.VarInt(2)  // REDSTONE (impulse)
	cbW.Byte(0x01) // trackOutput=true

	// Guest (non-op) must NOT be able to edit the command block.
	if err := guestH.handlePlay(protocol.Packet{ID: protocol.PlaySetCommandBlockSB, Data: cbW.Bytes()}); err != nil {
		t.Fatalf("guest handlePlay(PlaySetCommandBlockSB): %v", err)
	}
	if be, ok := srv.Chunks().CommandBlockEntityAt(cbX, cbY, cbZ); !ok || be.Command != "" {
		t.Fatalf("non-op edited command block: %+v", be)
	}

	// Op in Creative edits command block and triggers it -> executes /tp via custom dispatcher!
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlaySetCommandBlockSB, Data: cbW.Bytes()}); err != nil {
		t.Fatalf("op handlePlay(PlaySetCommandBlockSB): %v", err)
	}
	be, ok := srv.Chunks().CommandBlockEntityAt(cbX, cbY, cbZ)
	if !ok || be.Command != "tp Guest 20 70 20" {
		t.Fatalf("command block after PlaySetCommandBlockSB = %+v", be)
	}
	ran, ok := srv.TriggerCommandBlock(world.DimensionOverworld, cbX, cbY, cbZ)
	if !ok || ran.SuccessCount <= 0 {
		t.Fatalf("TriggerCommandBlock(/tp) = %+v (ok=%v), want SuccessCount>0", ran, ok)
	}
	gSnap := guestSess.Snapshot()
	if gSnap.X != 20 || gSnap.Y != 70 || gSnap.Z != 20 {
		t.Fatalf("Guest position after command block /tp = (%.1f, %.1f, %.1f), want (20, 70, 20)", gSnap.X, gSnap.Y, gSnap.Z)
	}

	// Verify /fill and /execute also work through the wired custom command block dispatcher.
	fillW := protocol.NewWriter(64)
	fillW.Position(cbX, cbY, cbZ)
	fillW.String("execute positioned ~ ~2 ~ run fill ~0 ~0 ~0 ~1 ~0 ~0 minecraft:gold_block")
	fillW.VarInt(2)
	fillW.Byte(0x01)
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlaySetCommandBlockSB, Data: fillW.Bytes()}); err != nil {
		t.Fatalf("handlePlay(PlaySetCommandBlockSB execute+fill): %v", err)
	}
	ran, _ = srv.TriggerCommandBlock(world.DimensionOverworld, cbX, cbY, cbZ)
	if ran.SuccessCount <= 0 {
		t.Fatalf("TriggerCommandBlock(execute+fill) failed: %+v", ran)
	}
	if got := world.BlockName(srv.Chunks().GetBlock(cbX, cbY+2, cbZ)); got != "minecraft:gold_block" {
		t.Fatalf("block at (%d,%d,%d) = %q, want minecraft:gold_block", cbX, cbY+2, cbZ, got)
	}

	// 2. Structure block update via PlaySetStructureBlockSB (0x3b).
	sbX, sbY, sbZ := 12, 65, 11
	sbState, ok := world.BlockStateByName("minecraft:structure_block", map[string]string{"mode": "save"})
	if !ok {
		t.Fatal("missing minecraft:structure_block")
	}
	srv.Chunks().SetBlock(sbX, sbY, sbZ, sbState)
	sbW := protocol.NewWriter(64)
	sbW.Position(sbX, sbY, sbZ)
	sbW.VarInt(0) // UPDATE_DATA
	sbW.VarInt(0) // SAVE
	sbW.String("minecraft:test_house")
	sbW.Byte(byte(int8(1))) // offsetX
	sbW.Byte(byte(int8(2))) // offsetY
	sbW.Byte(byte(int8(3))) // offsetZ
	sbW.Byte(4)             // sizeX
	sbW.Byte(5)             // sizeY
	sbW.Byte(6)             // sizeZ
	sbW.VarInt(1)           // LEFT_RIGHT
	sbW.VarInt(1)           // CLOCKWISE_90
	sbW.String("meta")
	sbW.Float32(0.75)
	sbW.VarLong(42)
	sbW.Byte(0x01 | 0x04 | 0x08) // ignoreEntities + showBoundingBox + strict
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlaySetStructureBlockSB, Data: sbW.Bytes()}); err != nil {
		t.Fatalf("handlePlay(PlaySetStructureBlockSB): %v", err)
	}
	sbe, ok := srv.Chunks().StructureBlockDataAt(sbX, sbY, sbZ)
	if !ok || sbe.Name != "minecraft:test_house" || sbe.SizeX != 4 || sbe.SizeY != 5 || sbe.SizeZ != 6 || !sbe.Strict || sbe.Rotation != world.StructureRotationClockwise90 {
		t.Fatalf("unexpected structure block data: %+v (ok=%v)", sbe, ok)
	}

	// 3. Jigsaw block update via PlaySetJigsawBlockSB (0x3a) & generate via PlayJigsawGenerateSB (0x1b).
	jgX, jgY, jgZ := 14, 65, 11
	if _, _, ok := srv.PlaceJigsawBlock(world.DimensionOverworld, jgX, jgY, jgZ, "north", "north"); !ok {
		t.Fatal("PlaceJigsawBlock failed")
	}
	jgW := protocol.NewWriter(64)
	jgW.Position(jgX, jgY, jgZ)
	jgW.String("minecraft:door")
	jgW.String("minecraft:hallway")
	jgW.String("minecraft:village/plains/houses")
	jgW.String("minecraft:oak_planks")
	jgW.String("rollable")
	jgW.VarInt(3) // selectionPriority
	jgW.VarInt(5) // placementPriority
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlaySetJigsawBlockSB, Data: jgW.Bytes()}); err != nil {
		t.Fatalf("handlePlay(PlaySetJigsawBlockSB): %v", err)
	}
	jbe, ok := srv.Chunks().JigsawBlockEntityAt(jgX, jgY, jgZ)
	if !ok || jbe.Name != "minecraft:door" || jbe.Target != "minecraft:hallway" || jbe.SelectionPriority != 3 || jbe.PlacementPriority != 5 {
		t.Fatalf("unexpected jigsaw block data: %+v (ok=%v)", jbe, ok)
	}

	genW := protocol.NewWriter(16)
	genW.Position(jgX, jgY, jgZ)
	genW.VarInt(7)
	genW.Bool(true)
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlayJigsawGenerateSB, Data: genW.Bytes()}); err != nil {
		t.Fatalf("handlePlay(PlayJigsawGenerateSB): %v", err)
	}

	// 4. Command minecart packet PlaySetCommandMinecartSB (0x37).
	mcW := protocol.NewWriter(32)
	mcW.VarInt(9999)
	mcW.String("say hi")
	mcW.Bool(true)
	if err := opH.handlePlay(protocol.Packet{ID: protocol.PlaySetCommandMinecartSB, Data: mcW.Bytes()}); err != nil {
		t.Fatalf("handlePlay(PlaySetCommandMinecartSB): %v", err)
	}
}

func TestCommandTreeCustomSuggestionsOpFilteringAndOpDeopResync(t *testing.T) {
	// 1. DefaultCommandTree greedyCmd nodes carry CommandFlagCustomSuggestions + "minecraft:ask_server".
	fullLits, suggs := decodeCommandTreeRootLiterals(t, EncodeCommandsPacket())
	for _, cmd := range []string{"give", "gamerule", "setblock", "fill", "effect", "execute", "scoreboard", "help"} {
		if !fullLits[cmd] {
			t.Fatalf("DefaultCommandTree missing literal %q", cmd)
		}
		if got := suggs[cmd]; got != "minecraft:ask_server" {
			t.Errorf("command %q suggestionID = %q, want %q", cmd, got, "minecraft:ask_server")
		}
	}

	// 2. Non-op tree keeps level-0 commands and hides op-only commands.
	nonOpLits, _ := decodeCommandTreeRootLiterals(t, EncodeCommandsPacketForPermission(false))
	for _, allowed := range []string{"help", "list", "me", "msg", "tell", "w", "teammsg", "tm", "trigger", "seed", "random"} {
		if !nonOpLits[allowed] {
			t.Errorf("non-op command tree missing allowed command %q", allowed)
		}
	}
	for _, adminOnly := range []string{"tp", "teleport", "gamemode", "give", "op", "deop", "stop", "setblock", "fill", "execute", "say", "kill", "kick", "ban"} {
		if nonOpLits[adminOnly] {
			t.Errorf("non-op command tree leaked admin command %q", adminOnly)
		}
	}

	// 3. /op and /deop re-send PlayCommands to target player with updated tree.
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	adminProf := server.Profile{Name: "Admin", UUID: server.OfflineUUID("Admin")}
	bobProf := server.Profile{Name: "Bob", UUID: server.OfflineUUID("Bob")}
	_ = srv.GrantOp(adminProf)

	var bobPackets []protocol.Packet
	bobSess, err := srv.RegisterPlayer(bobProf, func(id int32, body []byte) error {
		cp := append([]byte(nil), body...)
		bobPackets = append(bobPackets, protocol.Packet{ID: id, Data: cp})
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer Bob: %v", err)
	}
	if srv.HasAdminPermission(bobSess) {
		t.Fatal("Bob should not be admin initially")
	}

	// /op Bob -> Bob receives PlayCommands containing admin commands.
	bobPackets = nil
	reply := ExecuteCommand(srv, nil, "op Bob")
	if reply != "Made Bob a server operator" {
		t.Fatalf("/op Bob reply = %q", reply)
	}
	var opCmdPayload []byte
	for _, p := range bobPackets {
		if p.ID == protocol.PlayCommands {
			opCmdPayload = p.Data
		}
	}
	if len(opCmdPayload) == 0 {
		t.Fatal("expected PlayCommands to be sent to Bob on /op")
	}
	afterOpLits, _ := decodeCommandTreeRootLiterals(t, opCmdPayload)
	if !afterOpLits["gamemode"] || !afterOpLits["tp"] {
		t.Fatalf("after /op Bob, PlayCommands missing admin commands")
	}

	// /deop Bob -> Bob receives PlayCommands with admin commands removed.
	bobPackets = nil
	reply = ExecuteCommand(srv, nil, "deop Bob")
	if reply != "Made Bob no longer a server operator" {
		t.Fatalf("/deop Bob reply = %q", reply)
	}
	var deopCmdPayload []byte
	for _, p := range bobPackets {
		if p.ID == protocol.PlayCommands {
			deopCmdPayload = p.Data
		}
	}
	if len(deopCmdPayload) == 0 {
		t.Fatal("expected PlayCommands to be sent to Bob on /deop")
	}
	afterDeopLits, _ := decodeCommandTreeRootLiterals(t, deopCmdPayload)
	if afterDeopLits["gamemode"] || afterDeopLits["tp"] {
		t.Fatalf("after /deop Bob, PlayCommands still contains admin commands")
	}
	if !afterDeopLits["help"] || !afterDeopLits["msg"] {
		t.Fatalf("after /deop Bob, PlayCommands missing non-op commands")
	}
}

func TestBeginPlayInitialSyncCreativeGroundedAbilitiesAndFallbackHungerTick(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	// Configure active thunderstorm, custom gamerules, and custom tick state before join.
	srv.SetWeather(server.WeatherThunder, 600)
	srv.SetDoImmediateRespawn(true)
	srv.SetDoLimitedCrafting(true)
	srv.SetTickRate(40.0)
	srv.SetTickFrozen(true)

	rec := &recordingConn{}
	ctx, cancel := context.WithCancel(context.Background())
	h := &handler{
		conn:         NewConn(rec),
		srv:          srv,
		log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		ctx:          ctx,
		viewDistance: 2,
	}
	h.conn.Profile = server.Profile{Name: "JoinSyncPlayer", UUID: server.OfflineUUID("JoinSyncPlayer")}
	h.conn.SetState(protocol.StatePlay)
	defer func() {
		cancel()
		h.releaseServerTickLoop()
		if h.session != nil {
			srv.UnregisterPlayer(h.session)
		}
	}()

	if err := h.beginPlay(); err != nil {
		t.Fatalf("beginPlay: %v", err)
	}
	_ = h.conn.Flush()
	pkts := rec.take(t)

	var (
		sawBeginRain        bool
		sawRainLevel        bool
		sawThunderLevel     bool
		sawImmediateRespawn bool
		sawLimitedCrafting  bool
		sawGameRuleValues   bool
		sawTickingState     bool
		sawUpdateAttributes bool
		gotAbilitiesFlags   byte
		sawAbilities        bool
		gotTickRate         float32
		gotTickFrozen       bool
	)
	for _, pkt := range pkts {
		switch pkt.ID {
		case protocol.PlayGameEvent:
			r := pkt.Body()
			ev, _ := r.ReadByte()
			val, _ := r.Float32()
			switch ev {
			case server.GameEventBeginRaining:
				sawBeginRain = true
			case server.GameEventRainLevelChange:
				if val == 1.0 {
					sawRainLevel = true
				}
			case server.GameEventThunderLevelChange:
				if val == 1.0 {
					sawThunderLevel = true
				}
			case protocol.GameEventEnableRespawnScreen:
				if val == 1.0 {
					sawImmediateRespawn = true
				}
			case protocol.GameEventLimitedCrafting:
				if val == 1.0 {
					sawLimitedCrafting = true
				}
			}
		case protocol.PlayGameRuleValues:
			rules, err := server.DecodeGameRuleValuesPacket(pkt.Body())
			if err != nil {
				t.Fatalf("DecodeGameRuleValuesPacket: %v", err)
			}
			if rules["minecraft:doImmediateRespawn"] == "true" && rules["minecraft:doLimitedCrafting"] == "true" {
				sawGameRuleValues = true
			}
		case protocol.PlayTickingState:
			r := pkt.Body()
			gotTickRate, _ = r.Float32()
			gotTickFrozen, _ = r.Bool()
			sawTickingState = true
		case protocol.PlayUpdateAttributes:
			sawUpdateAttributes = true
		case protocol.PlayAbilities:
			gotAbilitiesFlags, _ = pkt.Body().ReadByte()
			sawAbilities = true
		}
	}

	if !sawBeginRain || !sawRainLevel || !sawThunderLevel {
		t.Errorf("missing initial weather packets: beginRain=%v rainLevel=%v thunderLevel=%v", sawBeginRain, sawRainLevel, sawThunderLevel)
	}
	if !sawImmediateRespawn || !sawLimitedCrafting || !sawGameRuleValues {
		t.Errorf("missing initial gamerule sync: immediateRespawn=%v limitedCrafting=%v gameRuleValues=%v", sawImmediateRespawn, sawLimitedCrafting, sawGameRuleValues)
	}
	if !sawTickingState || gotTickRate != 40.0 || !gotTickFrozen {
		t.Errorf("PlayTickingState = (seen=%v, rate=%v, frozen=%v), want (true, 40.0, true)", sawTickingState, gotTickRate, gotTickFrozen)
	}
	if !sawUpdateAttributes {
		t.Errorf("missing PlayUpdateAttributes (0x83) on join")
	}
	// Creative join while grounded must NOT force flying=true (0x02): want 0x0D (0x01|0x04|0x08).
	if !sawAbilities || gotAbilitiesFlags != 0x0D {
		t.Errorf("Creative grounded PlayAbilities = (seen=%v, flags=%#x), want (true, 0x0d)", sawAbilities, gotAbilitiesFlags)
	}

	// Verify Creative player who IS already flying retains flying=true (0x0F).
	h.session.SetFlying(true)
	_ = rec.take(t)
	if err := h.sendPlayerAbilities(); err != nil {
		t.Fatalf("sendPlayerAbilities(flying): %v", err)
	}
	_ = h.conn.Flush()
	var flyFlags byte
	var sawFlyAbilities bool
	for _, p := range rec.take(t) {
		if p.ID == protocol.PlayAbilities {
			flyFlags, _ = p.Body().ReadByte()
			sawFlyAbilities = true
		}
	}
	if !sawFlyAbilities || flyFlags != 0x0F {
		t.Errorf("Creative already-flying PlayAbilities = (seen=%v, flags=%#x), want (true, 0x0f)", sawFlyAbilities, flyFlags)
	}

	// Verify fallback tick loop ticks TickAllPlayersHunger() when !srv.IsSpawningActive().
	if srv.IsSpawningActive() {
		t.Fatal("expected IsSpawningActive() == false in this test")
	}
	_ = srv.SetPlayerGameMode(h.session, server.GameModeSurvival)
	srv.SetPlayerHealth(h.session, 16.0, 20, 5.0) // full food + saturation -> natural regen ticks via TickAllPlayersHunger
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h.session.Snapshot().Health > 16.0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("fallback tick loop did not tick TickAllPlayersHunger: health stayed at %.1f", h.session.Snapshot().Health)
}
