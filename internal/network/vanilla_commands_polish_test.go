package network

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestVanillaCommandsQuoteAndSNBTParsing(t *testing.T) {
	cases := []struct {
		name     string
		line     string
		wantCmd  string
		wantArgs []string
	}{
		{
			name:     "give_with_single_quoted_json_custom_name",
			line:     `/give @p diamond_sword[custom_name='"Excalibur Sword"'] 1`,
			wantCmd:  "give",
			wantArgs: []string{"@p", `diamond_sword[custom_name='"Excalibur Sword"']`, "1"},
		},
		{
			name:     "summon_with_snbt_custom_name",
			line:     `/summon zombie ~ ~ ~ {CustomName:'"King Zombie"'}`,
			wantCmd:  "summon",
			wantArgs: []string{"zombie", "~", "~", "~", `{CustomName:'"King Zombie"'}`},
		},
		{
			name:     "escaped_quotes_and_backslashes",
			line:     `/summon zombie ~ ~ ~ {CustomName:"King \"The Great\" \\ Zombie", Health:40.0f}`,
			wantCmd:  "summon",
			wantArgs: []string{"zombie", "~", "~", "~", `{CustomName:"King \"The Great\" \\ Zombie", Health:40.0f}`},
		},
		{
			name:     "brackets_inside_quoted_strings",
			line:     `/tellraw @a {"text":"Hello [world] {1}"}`,
			wantCmd:  "tellraw",
			wantArgs: []string{"@a", `{"text":"Hello [world] {1}"}`},
		},
		{
			name:     "selector_with_quoted_name",
			line:     `/tp @e[name="King Zombie",limit=1] 0 64 0`,
			wantCmd:  "tp",
			wantArgs: []string{`@e[name="King Zombie",limit=1]`, "0", "64", "0"},
		},
		{
			name:     "contractions_not_mangled",
			line:     `/say It's a great day, don't stop`,
			wantCmd:  "say",
			wantArgs: []string{"It's", "a", "great", "day,", "don't", "stop"},
		},
		{
			name:     "quoted_standalone_arg",
			line:     `/bossbar add test:bar "My Boss Bar"`,
			wantCmd:  "bossbar",
			wantArgs: []string{"add", "test:bar", `"My Boss Bar"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseCommandLine(tc.line)
			if err != nil {
				t.Fatalf("ParseCommandLine(%q) err = %v", tc.line, err)
			}
			if parsed.Name != tc.wantCmd {
				t.Fatalf("Name = %q, want %q", parsed.Name, tc.wantCmd)
			}
			if !slices.Equal(parsed.Args, tc.wantArgs) {
				t.Fatalf("Args = %#v, want %#v", parsed.Args, tc.wantArgs)
			}
		})
	}

	if _, err := ParseCommandLine("   /   "); err == nil {
		t.Fatal("expected error for empty slash command")
	}

	// End-to-end execution of spaced SNBT/component commands.
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: server.OfflineUUID("Alice")}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(alice)
	_ = srv.TeleportPlayer(alice, 8.5, float64(world.FlatSurfaceY+1), 8.5, 0, 0)

	giveReply := ExecuteCommand(srv, alice, `/give @s minecraft:diamond_sword[custom_name='"Excalibur Sword"'] 1`)
	if !strings.Contains(giveReply, "Alice") {
		t.Fatalf("/give spaced custom_name = %q", giveReply)
	}
	foundSword := false
	for slot := 0; slot < world.PlayerInventorySlots; slot++ {
		st := alice.InventorySlot(slot)
		if st.ResolvedID() == "minecraft:diamond_sword" {
			meta := server.GetSlotItemMeta(alice, slot)
			if meta.CustomName != "Excalibur Sword" {
				t.Fatalf("given sword CustomName = %q, want %q", meta.CustomName, "Excalibur Sword")
			}
			foundSword = true
			break
		}
	}
	if !foundSword {
		t.Fatal("expected /give diamond_sword with spaced custom_name in inventory")
	}

	summonReply := ExecuteCommand(srv, alice, `/summon minecraft:zombie 10 65 10 {CustomName:'"King Zombie"'}`)
	if !strings.Contains(summonReply, "Summoned new minecraft:zombie") {
		t.Fatalf("/summon spaced CustomName = %q", summonReply)
	}

	setblockReply := ExecuteCommand(srv, alice, `/setblock 12 64 12 minecraft:furnace{CustomName:"Hot Smelter"} replace`)
	if !strings.Contains(setblockReply, "Changed the block at 12, 64, 12") {
		t.Fatalf("/setblock spaced CustomName = %q", setblockReply)
	}
	if f, ok := srv.FurnaceAt(12, 64, 12); !ok || f.CustomName != "Hot Smelter" {
		t.Fatalf("furnace CustomName = %q (ok=%v), want %q", f.CustomName, ok, "Hot Smelter")
	}
}

func TestVanillaCommandsLocateBiomeAndStructure(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.WorldSeed = 12345
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	op, err := srv.RegisterPlayer(server.Profile{Name: "Locator", UUID: server.OfflineUUID("Locator")}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(op)
	_ = srv.TeleportPlayer(op, 0.5, 70, 0.5, 0, 0)

	// 1. /locate biome uses real worldgen biome source beyond r <= 64.
	forestReply := ExecuteCommand(srv, op, "/locate biome minecraft:forest")
	if !strings.Contains(forestReply, "The nearest minecraft:forest is at [") {
		t.Fatalf("/locate biome forest = %q", forestReply)
	}
	oceanTagReply := ExecuteCommand(srv, op, "/locate biome #minecraft:is_ocean")
	if !strings.Contains(oceanTagReply, "The nearest minecraft:") {
		t.Fatalf("/locate biome #minecraft:is_ocean = %q", oceanTagReply)
	}
	// Nether biome cannot be found in Overworld.
	netherInOW := ExecuteCommand(srv, op, "/locate biome minecraft:crimson_forest")
	if !strings.Contains(netherInOW, "Could not find") {
		t.Fatalf("/locate biome crimson_forest in Overworld = %q, want Could not find", netherInOW)
	}
	// Unknown biome rejected.
	if bad := ExecuteCommand(srv, op, "/locate biome minecraft:not_a_real_biome"); !strings.Contains(bad, "Unknown biome") {
		t.Fatalf("/locate biome unknown = %q", bad)
	}

	// 2. /locate structure validates target + dimension + real placement grid/biomes.
	village1 := ExecuteCommand(srv, op, "/locate structure #minecraft:village")
	village2 := ExecuteCommand(srv, op, "/locate structure #minecraft:village")
	if !strings.Contains(village1, "The nearest minecraft:village") || village1 != village2 {
		t.Fatalf("/locate structure #minecraft:village = %q / %q", village1, village2)
	}
	// Fortress must NOT be found in Overworld, and MUST be found in the Nether.
	fortressOW := ExecuteCommand(srv, op, "/locate structure minecraft:fortress")
	if !strings.Contains(fortressOW, "Could not find") {
		t.Fatalf("/locate structure fortress in Overworld = %q, want Could not find", fortressOW)
	}
	netherCtx := NewCommandContext(srv, op)
	netherCtx.Dimension = world.DimensionNether
	fortressNether := ExecuteCommandWithContext(srv, netherCtx, "/locate structure minecraft:fortress")
	if !strings.Contains(fortressNether, "The nearest minecraft:fortress is at [") {
		t.Fatalf("/locate structure fortress in Nether = %q", fortressNether)
	}
	// Unknown structure rejected.
	if badStruct := ExecuteCommand(srv, op, "/locate structure minecraft:fake_castle"); !strings.Contains(badStruct, "Unknown structure") {
		t.Fatalf("/locate structure unknown = %q", badStruct)
	}
}

func TestVanillaCommandsMissing2612CommandsAndOpLevels(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var viewerPackets []struct {
		id   int32
		body []byte
	}
	op, err := srv.RegisterPlayer(server.Profile{Name: "AdminOp", UUID: server.OfflineUUID("AdminOp")}, func(id int32, body []byte) error {
		mu.Lock()
		cp := append([]byte(nil), body...)
		viewerPackets = append(viewerPackets, struct {
			id   int32
			body []byte
		}{id: id, body: cp})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(op)
	if err := srv.GrantOp(op.Profile); err != nil {
		t.Fatal(err)
	}

	guest, err := srv.RegisterPlayer(server.Profile{Name: "Guest", UUID: server.OfflineUUID("Guest")}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(guest)
	_ = srv.TeleportPlayer(op, 8.5, 65, 8.5, 0, 0)
	_ = srv.TeleportPlayer(guest, 10.5, 65, 8.5, 0, 0)

	// 1. /version is level 0 (available to non-op and in non-op command tree).
	if got := ExecuteCommand(srv, guest, "/version"); got != "Minecraft 26.1.2 (protocol 775) — RegionIO" {
		t.Fatalf("/version (guest) = %q", got)
	}
	nonOpNodes, nonOpRoot := CommandTreeForPermission(false)
	hasVersion := false
	for _, cid := range nonOpNodes[nonOpRoot].Children {
		if nonOpNodes[cid].Name == "version" {
			hasVersion = true
			break
		}
	}
	if !hasVersion {
		t.Fatal("expected /version in non-op CommandTreeForPermission(false)")
	}

	// 2. Non-op is denied /save-off, /save-on, /reload, /datapack, /stopwatch, /swing.
	for _, cmd := range []string{"/save-off", "/save-on", "/reload", "/datapack list", "/stopwatch create lap", "/swing @s"} {
		if got := ExecuteCommand(srv, guest, cmd); !strings.Contains(got, "permission") {
			t.Fatalf("expected permission denial for guest running %q, got %q", cmd, got)
		}
	}

	// 3. /save-off and /save-on toggle autosave state cleanly.
	if !IsServerAutoSaveEnabled(srv) {
		t.Fatal("expected autosave enabled by default")
	}
	if got := ExecuteCommand(srv, op, "/save-off"); got != "Automatic saving is now disabled" {
		t.Fatalf("/save-off = %q", got)
	}
	if IsServerAutoSaveEnabled(srv) {
		t.Fatal("expected autosave disabled after /save-off")
	}
	if got := ExecuteCommand(srv, op, "/save-off"); got != "Saving is already turned off" {
		t.Fatalf("second /save-off = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/save-on"); got != "Automatic saving is now enabled" {
		t.Fatalf("/save-on = %q", got)
	}
	if !IsServerAutoSaveEnabled(srv) {
		t.Fatal("expected autosave enabled after /save-on")
	}
	if got := ExecuteCommand(srv, op, "/save-on"); got != "Saving is already turned on" {
		t.Fatalf("second /save-on = %q", got)
	}

	// 4. /reload confirms reload cleanly.
	if got := ExecuteCommand(srv, op, "/reload"); got != "Reloading!" {
		t.Fatalf("/reload = %q", got)
	}

	// 5. /datapack list [available|enabled].
	if got := ExecuteCommand(srv, op, "/datapack list"); !strings.Contains(got, "[vanilla]") {
		t.Fatalf("/datapack list = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/datapack list enabled"); !strings.Contains(got, "[vanilla]") {
		t.Fatalf("/datapack list enabled = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/datapack list available"); !strings.Contains(got, "no more data packs") {
		t.Fatalf("/datapack list available = %q", got)
	}

	// 6. /stopwatch create|query|restart|remove with deterministic clock.
	now := time.Unix(1_700_000_000, 0)
	prevClock := stopwatchClock
	stopwatchClock = func() time.Time { return now }
	defer func() { stopwatchClock = prevClock }()

	if got := ExecuteCommand(srv, op, "/stopwatch create race:lap1"); got != "Created stopwatch race:lap1" {
		t.Fatalf("/stopwatch create = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/stopwatch create race:lap1"); !strings.Contains(got, "already exists") {
		t.Fatalf("duplicate /stopwatch create = %q", got)
	}
	now = now.Add(2500 * time.Millisecond)
	if got := ExecuteCommand(srv, op, "/stopwatch query race:lap1"); !strings.Contains(got, "2.50 second(s)") {
		t.Fatalf("/stopwatch query = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/stopwatch query race:lap1 20"); !strings.Contains(got, "scaled: 50.00") {
		t.Fatalf("/stopwatch query scaled = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/stopwatch restart race:lap1"); got != "Restarted stopwatch race:lap1" {
		t.Fatalf("/stopwatch restart = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/stopwatch query race:lap1"); !strings.Contains(got, "0.00 second(s)") {
		t.Fatalf("/stopwatch query after restart = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/stopwatch remove race:lap1"); got != "Removed stopwatch race:lap1" {
		t.Fatalf("/stopwatch remove = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/stopwatch query race:lap1"); !strings.Contains(got, "does not exist") {
		t.Fatalf("/stopwatch query after remove = %q", got)
	}

	// 7. /swing <targets> [mainhand|offhand] broadcasts PlayAnimateCB (0x02).
	mu.Lock()
	viewerPackets = nil
	mu.Unlock()
	if got := ExecuteCommand(srv, op, "/swing Guest offhand"); got != "Swung offhand of Guest" {
		t.Fatalf("/swing offhand = %q", got)
	}
	if got := ExecuteCommand(srv, op, "/swing AdminOp"); got != "Swung mainhand of AdminOp" {
		t.Fatalf("/swing default mainhand = %q", got)
	}
	mu.Lock()
	pkts := append([]struct {
		id   int32
		body []byte
	}(nil), viewerPackets...)
	mu.Unlock()

	sawGuestOffhand := false
	sawOpMainhand := false
	for _, p := range pkts {
		if p.id != server.PlayAnimateCB {
			continue
		}
		eid, act, decErr := server.DecodeAnimatePacket(protocol.NewReader(p.body))
		if decErr != nil {
			t.Fatalf("DecodeAnimatePacket: %v", decErr)
		}
		if eid == guest.EntityID && act == server.AnimateSwingOffHand {
			sawGuestOffhand = true
		}
		if eid == op.EntityID && act == server.AnimateSwingMainHand {
			sawOpMainhand = true
		}
	}
	if !sawGuestOffhand || !sawOpMainhand {
		t.Fatalf("expected PlayAnimateCB swings (guestOff=%v, opMain=%v)", sawGuestOffhand, sawOpMainhand)
	}
}

func TestVanillaMovePlayerHorizontalCollisionFlag(t *testing.T) {
	if og, hc := DecodeMovePlayerFlags(0x00); og || hc {
		t.Fatalf("DecodeMovePlayerFlags(0x00) = (%v, %v), want (false, false)", og, hc)
	}
	if og, hc := DecodeMovePlayerFlags(0x01); !og || hc {
		t.Fatalf("DecodeMovePlayerFlags(0x01) = (%v, %v), want (true, false)", og, hc)
	}
	if og, hc := DecodeMovePlayerFlags(0x02); og || !hc {
		t.Fatalf("DecodeMovePlayerFlags(0x02) = (%v, %v), want (false, true)", og, hc)
	}
	if og, hc := DecodeMovePlayerFlags(0x03); !og || !hc {
		t.Fatalf("DecodeMovePlayerFlags(0x03) = (%v, %v), want (true, true)", og, hc)
	}

	h, _, sess, _ := newVanillaPlaceInteractHarness(t)
	defer ClearPlayerHorizontalCollision(sess)
	feetY := float64(world.FlatSurfaceY + 1)

	// 1. PlayMovePos with horizontalCollision=true, onGround=false (0x02).
	wPos := protocol.NewWriter(32)
	wPos.Float64(11.0)
	wPos.Float64(feetY)
	wPos.Float64(10.5)
	wPos.Byte(MovePlayerFlagHorizontalCollision)
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayMovePos, Data: wPos.Bytes()}); err != nil {
		t.Fatalf("PlayMovePos: %v", err)
	}
	if sess.Snapshot().OnGround || !PlayerHorizontalCollision(sess) || !h.horizontalCollision() {
		t.Fatalf("after PlayMovePos(0x02): onGround=%v hc=%v", sess.Snapshot().OnGround, PlayerHorizontalCollision(sess))
	}

	// 2. PlayMovePosRot with both flags set (0x03).
	wPosRot := protocol.NewWriter(40)
	wPosRot.Float64(11.5)
	wPosRot.Float64(feetY)
	wPosRot.Float64(10.5)
	wPosRot.Float32(45)
	wPosRot.Float32(10)
	wPosRot.Byte(MovePlayerFlagOnGround | MovePlayerFlagHorizontalCollision)
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayMovePosRot, Data: wPosRot.Bytes()}); err != nil {
		t.Fatalf("PlayMovePosRot: %v", err)
	}
	if !sess.Snapshot().OnGround || !PlayerHorizontalCollision(sess) {
		t.Fatalf("after PlayMovePosRot(0x03): onGround=%v hc=%v", sess.Snapshot().OnGround, PlayerHorizontalCollision(sess))
	}

	// 3. PlayMoveRot clears horizontalCollision (0x01).
	wRot := protocol.NewWriter(16)
	wRot.Float32(90)
	wRot.Float32(0)
	wRot.Byte(MovePlayerFlagOnGround)
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayMoveRot, Data: wRot.Bytes()}); err != nil {
		t.Fatalf("PlayMoveRot: %v", err)
	}
	if !sess.Snapshot().OnGround || PlayerHorizontalCollision(sess) {
		t.Fatalf("after PlayMoveRot(0x01): onGround=%v hc=%v", sess.Snapshot().OnGround, PlayerHorizontalCollision(sess))
	}

	// 4. PlayMoveStatusOnly sets horizontalCollision=true again (0x02).
	wStatus := protocol.NewWriter(4)
	wStatus.Byte(MovePlayerFlagHorizontalCollision)
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayMoveStatusOnly, Data: wStatus.Bytes()}); err != nil {
		t.Fatalf("PlayMoveStatusOnly: %v", err)
	}
	if sess.Snapshot().OnGround || !PlayerHorizontalCollision(sess) {
		t.Fatalf("after PlayMoveStatusOnly(0x02): onGround=%v hc=%v", sess.Snapshot().OnGround, PlayerHorizontalCollision(sess))
	}
}

func TestVanillaNoteBlockOnFacePlacementAndTuning(t *testing.T) {
	h, _, sess, cache := newVanillaPlaceInteractHarness(t)
	y := world.FlatSurfaceY + 1
	nbState, ok := world.BlockStateByName("minecraft:note_block", map[string]string{"note": "0", "instrument": "harp", "powered": "false"})
	if !ok {
		t.Fatal("missing minecraft:note_block state")
	}
	cache.SetBlock(12, y, 10, nbState)
	cache.SetBlock(12, y+1, 10, world.StateAir)

	// 1. Right-click north side face (face=2) while holding skeleton_skull -> tunes note block (0 -> 1).
	setMainHandItem(h, "minecraft:skeleton_skull", 2)
	sendUseItemOn(t, h, server.HandMain, 12, y, 10, 2, 0.5, 0.5, 0.0, 1)
	if props := world.BlockProperties(cache.GetBlock(12, y, 10)); props["note"] != "1" {
		t.Fatalf("expected note block note=1 after side click, got %+v", props)
	}
	if cache.GetBlock(12, y+1, 10) != world.StateAir {
		t.Fatalf("expected air above note block after side click, got %s", world.BlockName(cache.GetBlock(12, y+1, 10)))
	}

	// 2. Right-click top face (face=1) while holding skeleton_skull (not sneaking) -> passes through to place skull on top!
	sendUseItemOn(t, h, server.HandMain, 12, y, 10, 1, 0.5, 1.0, 0.5, 2)
	if gotAbove := world.BlockName(cache.GetBlock(12, y+1, 10)); gotAbove != "minecraft:skeleton_skull" {
		t.Fatalf("expected skeleton_skull placed on top of note_block via InteractNoteBlockOnFace, got %q", gotAbove)
	}
	if props := world.BlockProperties(cache.GetBlock(12, y, 10)); props["note"] != "1" {
		t.Fatalf("expected note block note to stay 1 when placing top skull, got %+v", props)
	}

	// 3. Sneaking while holding stone on side face places stone instead of tuning note block.
	cache.SetBlock(12, y+1, 10, world.StateAir)
	sess.SetSneaking(true)
	setMainHandItem(h, "minecraft:stone", 4)
	sendUseItemOn(t, h, server.HandMain, 12, y, 10, 5, 1.0, 0.5, 0.5, 3) // face 5 = +X (east) -> (13, y, 10)
	if gotEast := world.BlockName(cache.GetBlock(13, y, 10)); gotEast != "minecraft:stone" {
		t.Fatalf("expected sneaking with stone to place stone at (13,%d,10), got %q", y, gotEast)
	}
	if props := world.BlockProperties(cache.GetBlock(12, y, 10)); props["note"] != "1" {
		t.Fatalf("expected note block note to remain 1 while sneaking with stone, got %+v", props)
	}
}
