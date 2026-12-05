package network

import (
	"context"
	"fmt"
	"io"
	"log/slog"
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

func TestReconfigPlayToConfigToPlayTCP(t *testing.T) {
	port := freeLocalPort(t)
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.CompressionThreshold = -1
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ln := NewListener(srv, slog.New(slog.NewTextHandler(io.Discard, nil)))
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- ln.ListenAndServe(ctx)
	}()

	c := dialServerWithRetry(t, addr)
	defer c.Close()

	// 1. Initial Handshake -> Login -> Configuration -> Play.
	_ = runE2ELoginAndConfiguration(t, c, "ReconfigPlayer", 2)

	// Read initial PlayLogin and PlayCommands to verify initial EntityID.
	var initialEntityID int32
	sawInitialCommands := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (!sawInitialCommands || initialEntityID == 0) {
		pkt, err := c.ReadPacket()
		if err != nil {
			t.Fatalf("read initial play packet: %v", err)
		}
		switch pkt.ID {
		case protocol.PlayLogin:
			eid, err := pkt.Body().Int32()
			if err != nil {
				t.Fatalf("read initial PlayLogin EntityID: %v", err)
			}
			initialEntityID = eid
		case protocol.PlayCommands:
			sawInitialCommands = true
		}
	}
	if initialEntityID <= 0 || !sawInitialCommands {
		t.Fatalf("initial join incomplete: entityID=%d sawCommands=%v", initialEntityID, sawInitialCommands)
	}

	// Place an item in the player's inventory and confirm count == 1.
	sess := srv.PlayerByName("ReconfigPlayer")
	if sess == nil {
		t.Fatal("ReconfigPlayer session missing after initial join")
	}
	pickID, ok := world.ItemNameToID("minecraft:diamond_pickaxe")
	if !ok {
		t.Fatal("missing minecraft:diamond_pickaxe item ID")
	}
	sess.SetInventorySlot(world.HotbarContainerOffset, world.NewItemStack(pickID, 1))
	if got := srv.PlayerCount(); got != 1 {
		t.Fatalf("PlayerCount before reload = %d, want 1", got)
	}

	// 2. Trigger Play -> Configuration reconfiguration via /reload over TCP!
	cmdW := protocol.NewWriter(16)
	cmdW.String("reload")
	if err := c.SendWriter(protocol.PlayChatCommand, cmdW); err != nil {
		t.Fatalf("send /reload: %v", err)
	}

	sawReloadChat := false
	sawStartConfig := false
	reconfigDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(reconfigDeadline) && !sawStartConfig {
		pkt, err := c.ReadPacket()
		if err != nil {
			t.Fatalf("read play packet awaiting PlayStartConfiguration: %v", err)
		}
		switch pkt.ID {
		case protocol.PlaySystemChat:
			sawReloadChat = true
		case protocol.PlayStartConfiguration:
			sawStartConfig = true
		}
	}
	if !sawStartConfig {
		t.Fatal("did not receive PlayStartConfiguration (0x76) after /reload")
	}
	if !sawReloadChat {
		t.Fatal("expected PlaySystemChat('Reloading!') before PlayStartConfiguration")
	}

	// 3. Client acknowledges reconfiguration (0x10) and enters StateConfiguration.
	if err := c.Send(protocol.PlayConfigurationAcknowledged, nil); err != nil {
		t.Fatalf("send PlayConfigurationAcknowledged: %v", err)
	}
	c.SetState(protocol.StateConfiguration)

	// Server must re-send Configuration packets (brand, enabled features, known packs).
	sawBrand := false
	sawFeatures := false
	sawKnownPacks := false
	for !sawKnownPacks {
		pkt, err := c.ReadPacket()
		if err != nil {
			t.Fatalf("read reconfiguration packet: %v", err)
		}
		switch pkt.ID {
		case protocol.ConfigCustomPayloadCB:
			sawBrand = true
		case protocol.ConfigUpdateEnabledFeatures:
			sawFeatures = true
		case protocol.ConfigKnownPacksCB:
			sawKnownPacks = true
		default:
			t.Fatalf("unexpected packet ID %#x during reconfiguration before KnownPacks", pkt.ID)
		}
	}
	if !sawBrand || !sawFeatures {
		t.Fatalf("reconfiguration missing brand=%v or features=%v", sawBrand, sawFeatures)
	}

	// Reply with client known packs -> server sends registries, tags, ConfigFinishClientbound.
	kpW := protocol.NewWriter(32)
	kpW.VarInt(1)
	kpW.String(registry.CorePack.Namespace).String(registry.CorePack.ID).String(registry.CorePack.Version)
	if err := c.SendWriter(protocol.ConfigKnownPacksServer, kpW); err != nil {
		t.Fatalf("send ConfigKnownPacksServer: %v", err)
	}

	regCount := 0
	sawTags := false
	sawFinish := false
	for !sawFinish {
		pkt, err := c.ReadPacket()
		if err != nil {
			t.Fatalf("read reconfiguration registry/finish packet: %v", err)
		}
		switch pkt.ID {
		case protocol.ConfigRegistryData:
			regCount++
		case protocol.ConfigUpdateTags:
			sawTags = true
		case protocol.ConfigFinishClientbound:
			sawFinish = true
		default:
			t.Fatalf("unexpected packet ID %#x during reconfiguration registries", pkt.ID)
		}
	}
	if regCount == 0 || !sawTags {
		t.Fatalf("reconfiguration expected registries (>0, got %d) and tags (%v)", regCount, sawTags)
	}

	// 4. Client sends ConfigFinishServerbound (0x03) -> back to StatePlay!
	if err := c.Send(protocol.ConfigFinishServerbound, nil); err != nil {
		t.Fatalf("send ConfigFinishServerbound: %v", err)
	}
	c.SetState(protocol.StatePlay)

	var reconfigEntityID int32
	sawReconfigContent := false
	sawReconfigCommands := false
	reenterDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(reenterDeadline) && (!sawReconfigCommands || !sawReconfigContent || reconfigEntityID == 0) {
		pkt, err := c.ReadPacket()
		if err != nil {
			t.Fatalf("read re-entered Play packet: %v", err)
		}
		switch pkt.ID {
		case protocol.PlayLogin:
			eid, err := pkt.Body().Int32()
			if err != nil {
				t.Fatalf("read re-entered PlayLogin EntityID: %v", err)
			}
			reconfigEntityID = eid
		case protocol.PlayContainerSetContent:
			sawReconfigContent = true
		case protocol.PlayCommands:
			sawReconfigCommands = true
		}
	}

	if reconfigEntityID != initialEntityID {
		t.Fatalf("reconfigured EntityID = %d, want preserved %d", reconfigEntityID, initialEntityID)
	}
	if !sawReconfigContent || !sawReconfigCommands {
		t.Fatalf("re-entered Play missing content=%v or commands=%v", sawReconfigContent, sawReconfigCommands)
	}
	if got := srv.PlayerCount(); got != 1 {
		t.Fatalf("PlayerCount after reconfiguration = %d, want 1 (no duplicate session)", got)
	}
	gotSlot := sess.InventorySlot(world.HotbarContainerOffset)
	if gotSlot.ResolvedID() != "minecraft:diamond_pickaxe" || gotSlot.Count != 1 {
		t.Fatalf("inventory slot after reconfiguration = %+v, want 1x diamond_pickaxe", gotSlot)
	}

	// 5. Verify unsolicited PlayConfigurationAcknowledged is rejected cleanly.
	rawMock := &recordingConn{}
	mockConn := NewConn(rawMock)
	defer mockConn.Close()
	mockConn.SetState(protocol.StatePlay)
	mockH := &handler{conn: mockConn, srv: srv, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := mockH.handlePlay(protocol.Packet{ID: protocol.PlayConfigurationAcknowledged}); err == nil {
		t.Fatal("expected unsolicited PlayConfigurationAcknowledged to return an error")
	}
}

func TestBrigadierTypedCommandTreeProtocol775(t *testing.T) {
	raw := EncodeCommandsPacket()
	nodes, rootIdx, err := DecodeCommandTreePacket(raw)
	if err != nil {
		t.Fatalf("DecodeCommandTreePacket: %v", err)
	}

	// Build a lookup from root literal name -> subtree parser IDs & custom suggestions.
	collectSubtreeParsers := func(rootLit string) (parsers map[int32]bool, childLiterals map[string]bool, hasAskServer bool) {
		parsers = make(map[int32]bool)
		childLiterals = make(map[string]bool)
		var startIdx int32 = -1
		for _, c := range nodes[rootIdx].Children {
			if nodes[c].Name == rootLit {
				startIdx = c
				break
			}
		}
		if startIdx < 0 {
			t.Fatalf("root command %q not found in DefaultCommandTree", rootLit)
		}
		seen := make(map[int32]bool)
		queue := append([]int32(nil), nodes[startIdx].Children...)
		for head := 0; head < len(queue); head++ {
			idx := queue[head]
			if seen[idx] {
				continue
			}
			seen[idx] = true
			n := nodes[idx]
			switch n.Flags & CommandNodeTypeMask {
			case CommandNodeLiteral:
				childLiterals[n.Name] = true
			case CommandNodeArgument:
				parsers[n.ParserID] = true
				if n.Flags&CommandFlagCustomSuggestions != 0 && n.SuggestionID == "minecraft:ask_server" {
					hasAskServer = true
				}
			}
			queue = append(queue, n.Children...)
		}
		return parsers, childLiterals, hasAskServer
	}

	checks := []struct {
		cmd          string
		wantParsers  []int32
		wantLiterals []string
		wantAskSrv   bool
	}{
		{"gamemode", []int32{ArgParserGameMode, ArgParserEntity}, nil, false},
		{"tp", []int32{ArgParserEntity, ArgParserVec3, ArgParserRotation}, []string{"facing", "entity", "eyes", "feet"}, false},
		{"teleport", []int32{ArgParserEntity, ArgParserVec3, ArgParserRotation}, nil, false},
		{"give", []int32{ArgParserEntity, ArgParserItemStack, ArgParserInteger}, nil, true},
		{"setblock", []int32{ArgParserBlockPos, ArgParserBlockState}, []string{"destroy", "keep", "replace", "strict"}, true},
		{"fill", []int32{ArgParserBlockPos, ArgParserBlockState, ArgParserBlockPredicate}, []string{"destroy", "hollow", "keep", "outline", "replace"}, true},
		{"time", []int32{ArgParserTime}, []string{"set", "add", "query", "day", "noon", "night", "midnight"}, false},
		{"weather", []int32{ArgParserTime}, []string{"clear", "rain", "thunder"}, false},
		{"difficulty", nil, []string{"peaceful", "easy", "normal", "hard"}, false},
		{"effect", []int32{ArgParserEntity, ArgParserResource, ArgParserInteger, ArgParserBool}, []string{"give", "clear", "infinite"}, true},
		{"summon", []int32{ArgParserResource, ArgParserVec3, ArgParserNBTCompoundTag}, nil, true},
		{"kill", []int32{ArgParserEntity}, nil, false},
		{"clear", []int32{ArgParserEntity, ArgParserItemPredicate, ArgParserInteger}, nil, true},
		{"xp", []int32{ArgParserEntity, ArgParserInteger}, []string{"add", "set", "query", "points", "levels"}, false},
		{"experience", []int32{ArgParserEntity, ArgParserInteger}, []string{"add", "set", "query", "points", "levels"}, false},
		{"say", []int32{ArgParserMessage}, nil, false},
		{"msg", []int32{ArgParserEntity, ArgParserMessage}, nil, false},
		{"tell", []int32{ArgParserEntity, ArgParserMessage}, nil, false},
		{"w", []int32{ArgParserEntity, ArgParserMessage}, nil, false},
		{"locate", []int32{ArgParserResourceOrTagKey, ArgParserResourceOrTag}, []string{"structure", "biome", "poi"}, true},
		{"place", []int32{ArgParserResourceKey, ArgParserBlockPos, ArgParserResourceLocation, ArgParserInteger, ArgParserTemplateRotation, ArgParserTemplateMirror, ArgParserFloat}, []string{"feature", "jigsaw", "structure", "template"}, true},
		{"waypoint", []int32{ArgParserEntity, ArgParserColor, ArgParserHexColor, ArgParserResourceLocation}, []string{"list", "modify", "color", "hex", "style", "set", "reset"}, true},
		{"dialog", []int32{ArgParserEntity, ArgParserDialog}, []string{"show", "clear"}, true},
	}

	for _, tc := range checks {
		parsers, lits, askSrv := collectSubtreeParsers(tc.cmd)
		for _, wp := range tc.wantParsers {
			if !parsers[wp] {
				t.Errorf("/%s missing parserID %d (got %v)", tc.cmd, wp, parsers)
			}
		}
		for _, wl := range tc.wantLiterals {
			if !lits[wl] {
				t.Errorf("/%s missing child literal %q", tc.cmd, wl)
			}
		}
		if tc.wantAskSrv && !askSrv {
			t.Errorf("/%s expected custom suggestion minecraft:ask_server on subtree", tc.cmd)
		}
	}

	// Non-op filtering hides admin commands (waypoint, dialog, place) while retaining msg/tell/w.
	nonOpLits, _ := decodeCommandTreeRootLiterals(t, EncodeCommandsPacketForPermission(false))
	for _, hidden := range []string{"waypoint", "dialog", "place", "give", "setblock", "fill", "effect", "summon"} {
		if nonOpLits[hidden] {
			t.Errorf("non-op tree leaked admin command %q", hidden)
		}
	}
	for _, allowed := range []string{"msg", "tell", "w", "help", "list", "seed"} {
		if !nonOpLits[allowed] {
			t.Errorf("non-op tree missing allowed command %q", allowed)
		}
	}
}

func TestPlaceFeatureTemplateStructureJigsaw(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	var (
		obsMu   sync.Mutex
		obsPkts []protocol.Packet
	)
	op, err := srv.RegisterPlayer(server.Profile{Name: "Builder", UUID: server.OfflineUUID("Builder")}, func(id int32, body []byte) error {
		obsMu.Lock()
		obsPkts = append(obsPkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		obsMu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(op)
	_ = srv.TeleportPlayer(op, 8.5, float64(world.FlatSurfaceY+1), 8.5, 0, 0)
	srv.SetPlayerViewDistance(op, 12)

	cache := srv.DimensionChunks(world.DimensionOverworld)
	baseY := world.FlatSurfaceY + 1

	countNonAirInBox := func(x0, y0, z0, x1, y1, z1 int, matchSubstr string) int {
		n := 0
		for y := y0; y <= y1; y++ {
			for z := z0; z <= z1; z++ {
				for x := x0; x <= x1; x++ {
					st := cache.GetBlock(x, y, z)
					if st == world.StateAir {
						continue
					}
					if matchSubstr == "" || strings.Contains(world.BlockName(st), matchSubstr) {
						n++
					}
				}
			}
		}
		return n
	}

	// 1. /place feature — trees, huge mushrooms, crimson/warped fungus, chorus, amethyst geode, ore vein, flower patch.
	featureCases := []struct {
		feature string
		x, y, z int
		wantSub string
		minCnt  int
	}{
		{"minecraft:oak", 10, baseY, 10, "oak_", 10},
		{"minecraft:birch", 25, baseY, 10, "birch_", 10},
		{"minecraft:spruce", 40, baseY, 10, "spruce_", 10},
		{"minecraft:cherry", 55, baseY, 10, "cherry_", 10},
		{"minecraft:dark_oak", 70, baseY, 10, "dark_oak_", 10},
		{"minecraft:mangrove", 85, baseY, 10, "mangrove_", 10},
		{"minecraft:pale_oak", 100, baseY, 10, "pale_oak_", 10},
		{"minecraft:azalea_tree", 115, baseY, 10, "azalea_leaves", 5},
		{"minecraft:huge_red_mushroom", 10, baseY, 30, "red_mushroom_block", 10},
		{"minecraft:huge_brown_mushroom", 25, baseY, 30, "brown_mushroom_block", 10},
		{"minecraft:crimson_fungus", 40, baseY, 30, "nether_wart_block", 10},
		{"minecraft:warped_fungus", 55, baseY, 30, "warped_wart_block", 10},
		{"minecraft:chorus_plant", 70, baseY, 30, "chorus_", 5},
		{"minecraft:amethyst_geode", 90, baseY + 8, 30, "amethyst", 15},
		{"minecraft:ore_diamond", 105, baseY + 5, 30, "diamond_ore", 4},
		{"minecraft:flower_plains", 120, baseY, 30, "", 5},
	}
	for _, fc := range featureCases {
		reply := ExecuteCommand(srv, op, fmt.Sprintf("/place feature %s %d %d %d", fc.feature, fc.x, fc.y, fc.z))
		if !strings.HasPrefix(reply, "Placed feature") {
			t.Fatalf("/place feature %s = %q", fc.feature, reply)
		}
		got := countNonAirInBox(fc.x-6, fc.y-5, fc.z-6, fc.x+6, fc.y+20, fc.z+6, fc.wantSub)
		if got < fc.minCnt {
			t.Errorf("/place feature %s placed only %d blocks matching %q, want >= %d", fc.feature, got, fc.wantSub, fc.minCnt)
		}
	}

	// Verify broadcasts were emitted to joined player.
	obsMu.Lock()
	sawBlockBroadcast := false
	for _, p := range obsPkts {
		if p.ID == protocol.PlayBlockUpdate || p.ID == protocol.PlaySectionBlocksUpdate {
			sawBlockBroadcast = true
			break
		}
	}
	obsMu.Unlock()
	if !sawBlockBroadcast {
		t.Fatal("expected block update broadcast packets from /place feature")
	}

	// 2. /place template using real embedded NBT structure template from structure_data.zip.
	tplReply := ExecuteCommand(srv, op, fmt.Sprintf("/place template minecraft:igloo/top 10 %d 60 clockwise_90 none", baseY))
	if !strings.HasPrefix(tplReply, "Placed template") {
		t.Fatalf("/place template igloo/top = %q", tplReply)
	}
	snowBlocks := countNonAirInBox(0, baseY, 50, 20, baseY+10, 75, "snow_block")
	if snowBlocks < 10 {
		t.Fatalf("/place template igloo/top placed only %d snow_block(s), want >= 10", snowBlocks)
	}

	// 3. /place structure (jigsaw village + template igloo + procedural desert_pyramid).
	strReply := ExecuteCommand(srv, op, fmt.Sprintf("/place structure minecraft:desert_pyramid 40 %d 60", baseY))
	if !strings.HasPrefix(strReply, "Placed structure") {
		t.Fatalf("/place structure desert_pyramid = %q", strReply)
	}
	sandstoneBlocks := countNonAirInBox(34, baseY, 54, 46, baseY+8, 66, "sandstone")
	if sandstoneBlocks < 20 {
		t.Fatalf("/place structure desert_pyramid placed only %d sandstone blocks, want >= 20", sandstoneBlocks)
	}

	// 4. /place jigsaw using real vanilla template pool from structure_data.zip.
	jigReply := ExecuteCommand(srv, op, fmt.Sprintf("/place jigsaw minecraft:village/plains/town_centers minecraft:empty 2 70 %d 70", baseY))
	if !strings.HasPrefix(jigReply, "Placed jigsaw") {
		t.Fatalf("/place jigsaw = %q", jigReply)
	}
	jigBlocks := countNonAirInBox(50, baseY-2, 50, 100, baseY+16, 100, "")
	if jigBlocks < 20 {
		t.Fatalf("/place jigsaw placed only %d blocks, want >= 20", jigBlocks)
	}
}

func TestWaypointCommandAndPacket0x8a(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	var (
		mu         sync.Mutex
		alicePkts  []protocol.Packet
		bobPkts    []protocol.Packet
		netherPkts []protocol.Packet
	)
	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: server.OfflineUUID("Alice")}, func(id int32, body []byte) error {
		mu.Lock()
		alicePkts = append(alicePkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(alice)
	bob, err := srv.RegisterPlayer(server.Profile{Name: "Bob", UUID: server.OfflineUUID("Bob")}, func(id int32, body []byte) error {
		mu.Lock()
		bobPkts = append(bobPkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(bob)
	netherP, err := srv.RegisterPlayer(server.Profile{Name: "NetherGuy", UUID: server.OfflineUUID("NetherGuy")}, func(id int32, body []byte) error {
		mu.Lock()
		netherPkts = append(netherPkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(netherP)

	_ = srv.TeleportPlayer(alice, 12.2, 65.0, -7.8, 0, 0)
	_ = srv.TeleportPlayer(bob, 20.0, 65.0, 0.0, 0, 0)
	netherP.SetDimension(world.DimensionNether)

	// /waypoint list
	listOut := ExecuteCommand(srv, alice, "/waypoint list")
	if !strings.Contains(listOut, "Alice") || !strings.Contains(listOut, "Bob") || strings.Contains(listOut, "NetherGuy") {
		t.Fatalf("/waypoint list = %q, want Alice & Bob only", listOut)
	}

	// /waypoint modify Alice color red
	mu.Lock()
	alicePkts, bobPkts, netherPkts = nil, nil, nil
	mu.Unlock()
	if out := ExecuteCommand(srv, alice, "/waypoint modify Alice color red"); !strings.Contains(out, "red") {
		t.Fatalf("/waypoint modify color red = %q", out)
	}

	mu.Lock()
	bobCopy := append([]protocol.Packet(nil), bobPkts...)
	aliceCopy := append([]protocol.Packet(nil), alicePkts...)
	netherCopy := append([]protocol.Packet(nil), netherPkts...)
	mu.Unlock()

	if len(aliceCopy) != 0 {
		t.Fatalf("self (Alice) unexpectedly received %d waypoint packets", len(aliceCopy))
	}
	if len(netherCopy) != 0 {
		t.Fatalf("Nether player unexpectedly received %d Overworld waypoint packets", len(netherCopy))
	}
	var wpPkt TrackedWaypointPacket
	foundWP := false
	for _, p := range bobCopy {
		if p.ID == protocol.PlayWaypoint {
			dec, err := DecodeWaypointPacket(p.Body())
			if err != nil {
				t.Fatalf("DecodeWaypointPacket: %v", err)
			}
			wpPkt = dec
			foundWP = true
		}
	}
	if !foundWP {
		t.Fatal("Bob did not receive PlayWaypoint (0x8a) packet")
	}
	if wpPkt.Operation != WaypointOpUpdate || !wpPkt.IsUUID || wpPkt.UUID != alice.Profile.UUID {
		t.Fatalf("unexpected waypoint header: %+v", wpPkt)
	}
	if !wpPkt.Icon.HasColor || wpPkt.Icon.ColorRGB != 0xFF5555 || wpPkt.Icon.Style != DefaultWaypointStyle {
		t.Fatalf("unexpected waypoint icon: %+v", wpPkt.Icon)
	}
	if wpPkt.Type != WaypointTypeVec3i || wpPkt.X != 12 || wpPkt.Y != 65 || wpPkt.Z != -8 {
		t.Fatalf("unexpected waypoint coords: %+v", wpPkt)
	}

	// /waypoint modify Alice color hex 12AB34 & style set minecraft:bowtie
	mu.Lock()
	bobPkts = nil
	mu.Unlock()
	if out := ExecuteCommand(srv, alice, "/waypoint modify Alice color hex 12AB34"); !strings.Contains(out, "#12AB34") {
		t.Fatalf("/waypoint modify color hex = %q", out)
	}
	if out := ExecuteCommand(srv, alice, "/waypoint modify Alice style set bowtie"); !strings.Contains(out, "minecraft:bowtie") {
		t.Fatalf("/waypoint modify style set = %q", out)
	}
	mu.Lock()
	lastWP := bobPkts[len(bobPkts)-1]
	mu.Unlock()
	dec, err := DecodeWaypointPacket(lastWP.Body())
	if err != nil {
		t.Fatalf("DecodeWaypointPacket after style set: %v", err)
	}
	if !dec.Icon.HasColor || dec.Icon.ColorRGB != 0x12AB34 || dec.Icon.Style != "minecraft:bowtie" {
		t.Fatalf("decoded icon after hex+style = %+v", dec.Icon)
	}

	// Verify round-trip for TRACK/UNTRACK/CHUNK/AZIMUTH waypoint variants.
	for _, sample := range []TrackedWaypointPacket{
		{Operation: WaypointOpUntrack, IsUUID: true, UUID: alice.Profile.UUID, Icon: WaypointIcon{Style: DefaultWaypointStyle}, Type: WaypointTypeEmpty},
		{Operation: WaypointOpTrack, IsUUID: false, StringID: "beacon:home", Icon: WaypointIcon{Style: "minecraft:default", HasColor: true, ColorRGB: 0x00FFAA}, Type: WaypointTypeChunk, ChunkX: -4, ChunkZ: 9},
		{Operation: WaypointOpUpdate, IsUUID: true, UUID: bob.Profile.UUID, Icon: WaypointIcon{Style: "minecraft:bowtie"}, Type: WaypointTypeAzimuth, AzimuthRad: 1.5},
	} {
		enc := EncodeWaypointPacket(sample)
		got, err := DecodeWaypointPacket(protocol.NewReader(enc))
		if err != nil {
			t.Fatalf("roundtrip %+v: %v", sample, err)
		}
		if got != sample {
			t.Fatalf("roundtrip mismatch:\n got=%+v\nwant=%+v", got, sample)
		}
	}
}

func TestDialogCommandAndPackets0x8b0x8c(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	var (
		mu   sync.Mutex
		pkts []protocol.Packet
	)
	player, err := srv.RegisterPlayer(server.Profile{Name: "DialogUser", UUID: server.OfflineUUID("DialogUser")}, func(id int32, body []byte) error {
		mu.Lock()
		pkts = append(pkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(player)

	// 1. Registry reference dialog: minecraft:server_links (index 2 -> VarInt(3)).
	out := ExecuteCommand(srv, player, "/dialog show @s minecraft:server_links")
	if !strings.Contains(out, "Showing dialog to DialogUser") {
		t.Fatalf("/dialog show registry = %q", out)
	}
	mu.Lock()
	showRegPkt := pkts[len(pkts)-1]
	mu.Unlock()
	if showRegPkt.ID != protocol.PlayShowDialog {
		t.Fatalf("packet ID = %#x, want PlayShowDialog (%#x)", showRegPkt.ID, protocol.PlayShowDialog)
	}
	isInline, regIdx, _, err := DecodeShowDialogPacket(showRegPkt.Data)
	if err != nil || isInline || regIdx != 2 {
		t.Fatalf("DecodeShowDialogPacket(registry) = inline=%v idx=%d err=%v, want false/2/nil", isInline, regIdx, err)
	}

	// 2. Inline SNBT dialog.
	out = ExecuteCommand(srv, player, `/dialog show DialogUser {type:"minecraft:notice",title:"Server Rules"}`)
	if !strings.Contains(out, "Showing dialog to DialogUser") {
		t.Fatalf("/dialog show inline = %q", out)
	}
	mu.Lock()
	showInlinePkt := pkts[len(pkts)-1]
	mu.Unlock()
	if showInlinePkt.ID != protocol.PlayShowDialog {
		t.Fatalf("inline packet ID = %#x, want PlayShowDialog", showInlinePkt.ID)
	}
	isInline, _, comp, err := DecodeShowDialogPacket(showInlinePkt.Data)
	if err != nil || !isInline || comp == nil {
		t.Fatalf("DecodeShowDialogPacket(inline) = inline=%v comp=%v err=%v", isInline, comp, err)
	}
	if v, ok := comp.Get("type"); !ok || v != nbt.String("minecraft:notice") {
		t.Fatalf("inline dialog type = %v (%v), want minecraft:notice", v, ok)
	}
	if v, ok := comp.Get("title"); !ok || v != nbt.String("Server Rules") {
		t.Fatalf("inline dialog title = %v (%v), want Server Rules", v, ok)
	}

	// 3. /dialog clear @s -> PlayClearDialog (0x8b) with empty payload.
	out = ExecuteCommand(srv, player, "/dialog clear @s")
	if !strings.Contains(out, "Cleared dialog for DialogUser") {
		t.Fatalf("/dialog clear = %q", out)
	}
	mu.Lock()
	clearPkt := pkts[len(pkts)-1]
	mu.Unlock()
	if clearPkt.ID != protocol.PlayClearDialog || len(clearPkt.Data) != 0 {
		t.Fatalf("clear packet = id=%#x len=%d, want PlayClearDialog/0", clearPkt.ID, len(clearPkt.Data))
	}

	// 4. Unknown dialog ID returns error without emitting PlayShowDialog.
	if out := ExecuteCommand(srv, player, "/dialog show @s minecraft:does_not_exist"); !strings.Contains(out, "Unknown dialog") {
		t.Fatalf("unknown dialog reply = %q", out)
	}
}

func TestMultiplayerSwingAndStepSoundBroadcast(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	var (
		mu         sync.Mutex
		selfPkts   []protocol.Packet
		obsPkts    []protocol.Packet
		netherPkts []protocol.Packet
	)
	rawSelf := &recordingConn{}
	connSelf := NewConn(rawSelf)
	defer connSelf.Close()
	connSelf.SetState(protocol.StatePlay)

	selfSess, err := srv.RegisterPlayer(server.Profile{Name: "Walker", UUID: server.OfflineUUID("Walker")}, func(id int32, body []byte) error {
		mu.Lock()
		selfPkts = append(selfPkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(selfSess)

	obsSess, err := srv.RegisterPlayer(server.Profile{Name: "Watcher", UUID: server.OfflineUUID("Watcher")}, func(id int32, body []byte) error {
		mu.Lock()
		obsPkts = append(obsPkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(obsSess)

	netherSess, err := srv.RegisterPlayer(server.Profile{Name: "NetherWatcher", UUID: server.OfflineUUID("NetherWatcher")}, func(id int32, body []byte) error {
		mu.Lock()
		netherPkts = append(netherPkts, protocol.Packet{ID: id, Data: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(netherSess)

	y := float64(world.FlatSurfaceY + 1)
	_ = srv.TeleportPlayer(selfSess, 8.5, y, 8.5, 0, 0)
	_ = srv.TeleportPlayer(obsSess, 10.5, y, 8.5, 0, 0)
	netherSess.SetDimension(world.DimensionNether)
	srv.SetPlayerViewDistance(obsSess, 4)

	h := &handler{
		conn:    connSelf,
		srv:     srv,
		session: selfSess,
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	defer h.cleanupReconfigAndRegistry()

	// 1. Arm-swing mainhand (0) and offhand (1) broadcast PlayAnimate (0x02) to Watcher only.
	mu.Lock()
	selfPkts, obsPkts, netherPkts = nil, nil, nil
	mu.Unlock()
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySwingSB, Data: server.EncodeSwingSBPacket(server.HandMain)}); err != nil {
		t.Fatalf("PlaySwingSB mainhand: %v", err)
	}
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySwingSB, Data: server.EncodeSwingSBPacket(server.HandOffHand)}); err != nil {
		t.Fatalf("PlaySwingSB offhand: %v", err)
	}
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySwingSB, Data: server.EncodeSwingSBPacket(99)}); err == nil {
		t.Fatal("expected error for invalid swing hand 99")
	}

	mu.Lock()
	obsCopy := append([]protocol.Packet(nil), obsPkts...)
	selfCopy := append([]protocol.Packet(nil), selfPkts...)
	netherCopy := append([]protocol.Packet(nil), netherPkts...)
	mu.Unlock()

	sawMain, sawOff := false, false
	for _, p := range obsCopy {
		if p.ID == protocol.PlayAnimate {
			eid, action, err := server.DecodeAnimatePacket(p.Body())
			if err != nil {
				t.Fatalf("DecodeAnimatePacket: %v", err)
			}
			if eid == selfSess.EntityID && action == server.AnimateSwingMainHand {
				sawMain = true
			}
			if eid == selfSess.EntityID && action == server.AnimateSwingOffHand {
				sawOff = true
			}
		}
	}
	if !sawMain || !sawOff {
		t.Fatalf("Watcher animate swings main=%v off=%v, want both true", sawMain, sawOff)
	}
	for _, p := range selfCopy {
		if p.ID == protocol.PlayAnimate {
			t.Fatal("Walker should not receive own PlayAnimate swing broadcast")
		}
	}
	for _, p := range netherCopy {
		if p.ID == protocol.PlayAnimate {
			t.Fatal("NetherWatcher should not receive Overworld PlayAnimate broadcast")
		}
	}

	// 2. Walking >= 1.6 blocks on flat grass emits block.grass.step sound to Watcher only.
	mu.Lock()
	selfPkts, obsPkts = nil, nil
	mu.Unlock()
	for step := 1; step <= 4; step++ {
		w := protocol.NewWriter(32)
		w.Float64(8.5 + float64(step)*0.6).Float64(y).Float64(8.5).Byte(MovePlayerFlagOnGround)
		if err := h.handlePlay(protocol.Packet{ID: protocol.PlayMovePos, Data: w.Bytes()}); err != nil {
			t.Fatalf("PlayMovePos step %d: %v", step, err)
		}
	}
	mu.Lock()
	obsCopy = append([]protocol.Packet(nil), obsPkts...)
	selfCopy = append([]protocol.Packet(nil), selfPkts...)
	mu.Unlock()

	sawStepSound := false
	for _, p := range obsCopy {
		if p.ID == protocol.PlaySound {
			sawStepSound = true
			break
		}
	}
	if !sawStepSound {
		t.Fatal("Watcher did not receive PlaySound footstep broadcast when Walker moved > 1.6 blocks")
	}
	for _, p := range selfCopy {
		if p.ID == protocol.PlaySound {
			t.Fatal("Walker should not receive own multiplayer footstep sound")
		}
	}
}
