package network

import (
	"context"
	"errors"
	"math"
	"net"
	"strings"
	"sync"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestDefaultCommandTreeWireEncoding(t *testing.T) {
	raw := EncodeCommandsPacket()
	r := protocol.NewReader(raw)

	count, err := r.VarInt()
	if err != nil {
		t.Fatalf("read node count: %v", err)
	}
	if count <= 0 {
		t.Fatalf("node count = %d, want > 0", count)
	}

	literals := make(map[string]bool)
	for i := int32(0); i < count; i++ {
		flags, err := r.ReadByte()
		if err != nil {
			t.Fatalf("node %d flags: %v", i, err)
		}
		childCount, err := r.VarInt()
		if err != nil {
			t.Fatalf("node %d childCount: %v", i, err)
		}
		for c := int32(0); c < childCount; c++ {
			childIdx, err := r.VarInt()
			if err != nil {
				t.Fatalf("node %d child %d: %v", i, c, err)
			}
			if childIdx < 0 || childIdx >= count {
				t.Fatalf("node %d child index %d out of range [0,%d)", i, childIdx, count)
			}
		}
		if flags&CommandFlagRedirect != 0 {
			if _, err := r.VarInt(); err != nil {
				t.Fatalf("node %d redirect: %v", i, err)
			}
		}
		switch flags & CommandNodeTypeMask {
		case CommandNodeRoot:
			if i != 0 {
				t.Fatalf("unexpected root node at index %d", i)
			}
		case CommandNodeLiteral:
			name, err := r.String()
			if err != nil {
				t.Fatalf("node %d literal name: %v", i, err)
			}
			literals[name] = true
		case CommandNodeArgument:
			if _, err := r.String(); err != nil {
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
				// singleton argument info: 0 property bytes
			default:
				t.Fatalf("node %d unexpected parserID %d", i, parserID)
			}
			if flags&CommandFlagCustomSuggestions != 0 {
				if _, err := r.String(); err != nil {
					t.Fatalf("node %d suggestion id: %v", i, err)
				}
			}
		}
	}

	rootIdx, err := r.VarInt()
	if err != nil {
		t.Fatalf("read rootIndex: %v", err)
	}
	if rootIdx != 0 {
		t.Fatalf("rootIndex = %d, want 0", rootIdx)
	}
	if r.Remaining() != 0 {
		t.Fatalf("trailing %d bytes in commands packet", r.Remaining())
	}

	for _, want := range []string{"tp", "teleport", "execute", "gamemode", "time", "query", "weather", "clear", "rain", "thunder", "seed", "save-all", "stop", "list", "help", "function", "schedule"} {
		if !literals[want] {
			t.Errorf("command tree missing literal %q", want)
		}
	}
}

func TestParseCommandHelpers(t *testing.T) {
	cmd, err := ParseCommandLine("  /tp Alice ~10 64 ~-5  ")
	if err != nil {
		t.Fatalf("ParseCommandLine: %v", err)
	}
	if cmd.Name != "tp" || len(cmd.Args) != 4 || cmd.Args[0] != "Alice" || cmd.Args[1] != "~10" {
		t.Fatalf("unexpected ParsedCommand: %+v", cmd)
	}

	c1, err := ParseCoordArg("125.5")
	if err != nil || c1.Relative || c1.Resolve(10) != 125.5 {
		t.Fatalf("ParseCoordArg(125.5) = %+v, %v", c1, err)
	}
	c2, err := ParseCoordArg("~-4.5")
	if err != nil || !c2.Relative || c2.Resolve(10) != 5.5 {
		t.Fatalf("ParseCoordArg(~-4.5) = %+v, %v", c2, err)
	}
	c3, err := ParseCoordArg("~")
	if err != nil || !c3.Relative || c3.Resolve(42) != 42 {
		t.Fatalf("ParseCoordArg(~) = %+v, %v", c3, err)
	}

	for raw, want := range map[string]uint8{
		"survival":  server.GameModeSurvival,
		"0":         server.GameModeSurvival,
		"creative":  server.GameModeCreative,
		"c":         server.GameModeCreative,
		"adventure": server.GameModeAdventure,
		"spectator": server.GameModeSpectator,
		"3":         server.GameModeSpectator,
	} {
		got, _, err := ParseGameMode(raw)
		if err != nil || got != want {
			t.Fatalf("ParseGameMode(%q) = (%d, %v), want %d", raw, got, err, want)
		}
	}

	for raw, want := range map[string]int64{
		"day":      1000,
		"noon":     6000,
		"night":    13000,
		"midnight": 18000,
		"500":      500,
		"10s":      200,
		"0.5d":     12000,
		"40t":      40,
	} {
		got, err := ParseTimeValue(raw, true)
		if err != nil || got != want {
			t.Fatalf("ParseTimeValue(%q) = (%d, %v), want %d", raw, got, err, want)
		}
	}
}

func TestExecuteCommandsAndConsole(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.WorldSeed = -778899
	cfg.MaxPlayers = 10
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}

	type sentPkt struct {
		id   int32
		body []byte
	}
	var mu sync.Mutex
	var alicePkts []sentPkt
	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: server.OfflineUUID("Alice")}, func(id int32, body []byte) error {
		mu.Lock()
		alicePkts = append(alicePkts, sentPkt{id: id, body: append([]byte(nil), body...)})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := srv.RegisterPlayer(server.Profile{Name: "Bob", UUID: server.OfflineUUID("Bob")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetPlayerTransform(alice, 10, 70, 20, 0, 0, true)
	srv.SetPlayerTransform(bob, 100, 80, -50, 90, 0, true)

	// /seed
	if got := ExecuteCommand(srv, alice, "/seed"); got != "Seed: [-778899]" {
		t.Fatalf("/seed = %q, want %q", got, "Seed: [-778899]")
	}

	// /list
	if got := ExecuteCommand(srv, alice, "/list"); !strings.Contains(got, "There are 2 of a max of 10 players online: Alice, Bob") {
		t.Fatalf("/list = %q", got)
	}

	// /help
	if got := ExecuteCommand(srv, alice, "/help"); !strings.Contains(got, "/tp") || !strings.Contains(got, "/gamemode") {
		t.Fatalf("/help = %q", got)
	}

	// /tp relative coordinates
	if got := ExecuteCommand(srv, alice, "/tp ~5 ~10 ~-5"); !strings.Contains(got, "15.00, 80.00, 15.00") {
		t.Fatalf("/tp relative = %q", got)
	}
	if snap := alice.Snapshot(); snap.X != 15 || snap.Y != 80 || snap.Z != 15 {
		t.Fatalf("alice position after relative tp = (%v, %v, %v), want (15, 80, 15)", snap.X, snap.Y, snap.Z)
	}

	// /tp to another player
	if got := ExecuteCommand(srv, alice, "/tp Bob"); !strings.Contains(got, "Teleported Alice to Bob") {
		t.Fatalf("/tp Bob = %q", got)
	}
	if snap := alice.Snapshot(); snap.X != 100 || snap.Y != 80 || snap.Z != -50 {
		t.Fatalf("alice position after tp Bob = (%v, %v, %v), want (100, 80, -50)", snap.X, snap.Y, snap.Z)
	}

	// /gamemode survival
	if got := ExecuteCommand(srv, alice, "/gamemode survival"); got != "Set own game mode to Survival Mode" {
		t.Fatalf("/gamemode survival = %q", got)
	}
	if snap := alice.Snapshot(); snap.GameMode != server.GameModeSurvival {
		t.Fatalf("alice GameMode = %d, want %d", snap.GameMode, server.GameModeSurvival)
	}

	// /time set noon and /time add 1000
	if got := ExecuteCommand(srv, alice, "/time set noon"); got != "Set the time to 6000" {
		t.Fatalf("/time set noon = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/time add 1000"); !strings.Contains(got, "7000") {
		t.Fatalf("/time add 1000 = %q", got)
	}
	if _, dt := srv.WorldTime(); dt != 7000 {
		t.Fatalf("world dayTime = %d, want 7000", dt)
	}
	if got := ExecuteCommand(srv, alice, "/time query daytime"); got != "The time is 7000" {
		t.Fatalf("/time query daytime = %q, want %q", got, "The time is 7000")
	}

	// /weather thunder, rain, clear
	if got := ExecuteCommand(srv, alice, "/weather thunder 10s"); got != "Set the weather to rain & thunder" {
		t.Fatalf("/weather thunder 10s = %q", got)
	}
	if !srv.IsRaining() || !srv.IsThundering() || srv.Weather().Kind() != server.WeatherThunder {
		t.Fatalf("weather after /weather thunder = %+v, want rain+thunder", srv.Weather())
	}
	if got := ExecuteCommand(srv, alice, "/weather clear"); got != "Set the weather to clear" {
		t.Fatalf("/weather clear = %q", got)
	}
	if srv.IsRaining() || srv.IsThundering() || srv.Weather().Kind() != server.WeatherClear {
		t.Fatalf("weather after /weather clear = %+v, want clear", srv.Weather())
	}

	// /gamerule doDaylightCycle & doWeatherCycle
	if got := ExecuteCommand(srv, alice, "/gamerule doDaylightCycle false"); got != "Gamerule doDaylightCycle is now set to: false" {
		t.Fatalf("/gamerule doDaylightCycle false = %q", got)
	}
	if srv.DaylightCycle() {
		t.Fatal("expected DaylightCycle() == false")
	}
	if got := ExecuteCommand(srv, alice, "/gamerule doDaylightCycle true"); got != "Gamerule doDaylightCycle is now set to: true" {
		t.Fatalf("/gamerule doDaylightCycle true = %q", got)
	}
	if !srv.DaylightCycle() {
		t.Fatal("expected DaylightCycle() == true")
	}
	if got := ExecuteCommand(srv, alice, "/gamerule doWeatherCycle false"); got != "Gamerule doWeatherCycle is now set to: false" {
		t.Fatalf("/gamerule doWeatherCycle false = %q", got)
	}
	if srv.WeatherCycle() {
		t.Fatal("expected WeatherCycle() == false")
	}
	if got := ExecuteCommand(srv, alice, "/gamerule doWeatherCycle true"); got != "Gamerule doWeatherCycle is now set to: true" {
		t.Fatalf("/gamerule doWeatherCycle true = %q", got)
	}

	// /spawnpoint & /setworldspawn
	if got := ExecuteCommand(srv, alice, "/spawnpoint ~ ~2 ~ 90"); !strings.Contains(got, "Set the spawn point for Alice to 100, 82, -50") {
		t.Fatalf("/spawnpoint = %q", got)
	}
	if snap := alice.Snapshot(); !snap.HasSpawn || !snap.SpawnForced || snap.SpawnX != 100 || snap.SpawnY != 82 || snap.SpawnZ != -50 {
		t.Fatalf("alice spawn point after /spawnpoint = %+v", snap)
	}
	if got := ExecuteCommand(srv, alice, "/setworldspawn 12 72 -8 45"); !strings.Contains(got, "Set the world spawn point to 12, 72, -8") {
		t.Fatalf("/setworldspawn = %q", got)
	}
	if wx, wy, wz, wAngle := srv.WorldSpawn(); wx != 12 || wy != 72 || wz != -8 || wAngle != 45 {
		t.Fatalf("world spawn after /setworldspawn = (%d, %d, %d, %v), want (12, 72, -8, 45)", wx, wy, wz, wAngle)
	}

	// /save-all
	if got := ExecuteCommand(srv, alice, "/save-all"); got != "Saved the game" {
		t.Fatalf("/save-all = %q", got)
	}

	// Console stdin execution via RunConsole (time set + stop).
	consoleIn := strings.NewReader("time set midnight\nstop\n")
	RunConsole(context.Background(), consoleIn, srv, nil)
	if _, dt := srv.WorldTime(); dt != 18000 {
		t.Fatalf("dayTime after console time set midnight = %d, want 18000", dt)
	}
	select {
	case <-srv.StopCh():
	default:
		t.Fatal("console stop did not close srv.StopCh()")
	}

	// Verify Alice received teleport, gamemode, time, and system chat packets.
	mu.Lock()
	defer mu.Unlock()
	seenIDs := make(map[int32]bool)
	for _, p := range alicePkts {
		seenIDs[p.id] = true
	}
	for _, wantID := range []int32{
		protocol.PlayPlayerPosition,
		protocol.PlayGameEvent,
		protocol.PlayAbilities,
		protocol.PlaySetTime,
		protocol.PlaySystemChat,
	} {
		if !seenIDs[wantID] {
			t.Errorf("Alice did not receive expected packet ID 0x%02x", wantID)
		}
	}
}

func TestTeleportPolishAndExecuteCommand(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.WorldSeed = 424242
	cfg.MaxPlayers = 10
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}

	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: server.OfflineUUID("Alice")}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := srv.RegisterPlayer(server.Profile{Name: "Bob", UUID: server.OfflineUUID("Bob")}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetPlayerTransform(alice, 0, 70, 0, 0, 0, true)   // facing south (+Z)
	srv.SetPlayerTransform(bob, 20, 70, 0, -90, 0, true) // at +X

	// 1. Local ^left ^up ^forwards coordinates: facing south (yaw=0, pitch=0),
	// ^0 ^2 ^10 moves +10 along +Z and +2 along +Y -> (0, 72, 10).
	if got := ExecuteCommand(srv, alice, "/teleport @s ^0 ^2 ^10"); !strings.Contains(got, "0.00, 72.00, 10.00") {
		t.Fatalf("/teleport local ^ coords = %q", got)
	}
	if snap := alice.Snapshot(); math.Abs(snap.X-0) > 1e-4 || math.Abs(snap.Y-72) > 1e-4 || math.Abs(snap.Z-10) > 1e-4 {
		t.Fatalf("alice pos after local ^ tp = (%v, %v, %v), want (0, 72, 10)", snap.X, snap.Y, snap.Z)
	}

	// 2. /tp with explicit rotation (<yaw> <pitch>) and relative rotation (~yaw ~pitch).
	if got := ExecuteCommand(srv, alice, "/tp @s 0 70 0 90 -15"); !strings.Contains(got, "0.00, 70.00, 0.00") {
		t.Fatalf("/tp with rotation = %q", got)
	}
	if snap := alice.Snapshot(); snap.Yaw != 90 || snap.Pitch != -15 {
		t.Fatalf("alice rot = (%v, %v), want (90, -15)", snap.Yaw, snap.Pitch)
	}
	if got := ExecuteCommand(srv, alice, "/tp @s ~ ~ ~ ~-45 ~15"); !strings.Contains(got, "0.00, 70.00, 0.00") {
		t.Fatalf("/tp with relative rotation = %q", got)
	}
	if snap := alice.Snapshot(); snap.Yaw != 45 || snap.Pitch != 0 {
		t.Fatalf("alice relative rot = (%v, %v), want (45, 0)", snap.Yaw, snap.Pitch)
	}

	// 3. /tp facing <x> <y> <z> and /tp facing entity <target> [eyes|feet].
	// Looking from (0, 70, 0) toward (10, 70, 0) (+X, east) gives yaw = -90, pitch = 0.
	if got := ExecuteCommand(srv, alice, "/tp @s 0 70 0 facing 10 70 0"); !strings.Contains(got, "Teleported Alice") {
		t.Fatalf("/tp facing coords = %q", got)
	}
	if snap := alice.Snapshot(); math.Abs(float64(snap.Yaw - -90)) > 1e-3 || math.Abs(float64(snap.Pitch)) > 1e-3 {
		t.Fatalf("alice facing +X rot = (%v, %v), want (-90, 0)", snap.Yaw, snap.Pitch)
	}
	// Looking from (0, 70, 0) toward Bob at (20, 70, 0) feet gives yaw = -90, pitch = 0.
	if got := ExecuteCommand(srv, alice, "/tp @s 0 70 0 facing entity Bob feet"); !strings.Contains(got, "Teleported Alice") {
		t.Fatalf("/tp facing entity Bob feet = %q", got)
	}
	if snap := alice.Snapshot(); math.Abs(float64(snap.Yaw - -90)) > 1e-3 || math.Abs(float64(snap.Pitch)) > 1e-3 {
		t.Fatalf("alice facing entity Bob feet rot = (%v, %v), want (-90, 0)", snap.Yaw, snap.Pitch)
	}

	// 4. Multi-target selector @a[distance=..30] and non-player entity @e[type=zombie].
	zombieID := srv.Entities().Add(&world.Entity{
		TypeName:  "minecraft:zombie",
		Dimension: world.DimensionOverworld,
		X:         5,
		Y:         70,
		Z:         5,
	})
	if got := ExecuteCommand(srv, alice, "/tp @e[type=zombie,distance=..20] 12 71 14"); !strings.Contains(got, "12.00, 71.00, 14.00") {
		t.Fatalf("/tp zombie = %q", got)
	}
	if z := srv.Entities().Get(zombieID); z == nil || z.X != 12 || z.Y != 71 || z.Z != 14 {
		t.Fatalf("zombie after /tp = %+v", z)
	}

	// 5. /execute as, at, positioned, rotated, align, anchored, in, if/unless, run.
	if got := ExecuteCommand(srv, alice, "/execute as Bob at @s positioned ~5 ~2 ~-3 align xyz run tp @s ~ ~ ~"); !strings.Contains(got, "25.00, 72.00, -3.00") {
		t.Fatalf("/execute as Bob at @s positioned align run tp = %q", got)
	}
	if snap := bob.Snapshot(); snap.X != 25 || snap.Y != 72 || snap.Z != -3 {
		t.Fatalf("bob pos after /execute = (%v, %v, %v), want (25, 72, -3)", snap.X, snap.Y, snap.Z)
	}

	// /execute if block & unless block
	stoneState := world.StateStone
	srv.Chunks().SetBlock(0, 69, 0, stoneState)
	if got := ExecuteCommand(srv, alice, "/execute if block 0 69 0 minecraft:stone"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if block stone = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/execute unless block 0 69 0 minecraft:stone run tp @s 99 99 99"); got != "" {
		t.Fatalf("/execute unless block stone should not run, got %q", got)
	}

	// /execute if blocks (region comparison)
	srv.Chunks().SetBlock(2, 69, 2, stoneState)
	if got := ExecuteCommand(srv, alice, "/execute if blocks 0 69 0 0 69 0 2 69 2 all"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if blocks = %q", got)
	}

	// /execute if entity & if dimension
	if got := ExecuteCommand(srv, alice, "/execute if entity @e[type=minecraft:zombie] if dimension minecraft:overworld"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if entity + dimension = %q", got)
	}

	// /execute if score (matches and operator comparison)
	ExecuteCommand(srv, alice, "/scoreboard objectives add pts dummy")
	_, _ = srv.SetScore("Alice", "pts", 15)
	_, _ = srv.SetScore("Bob", "pts", 10)
	if got := ExecuteCommand(srv, alice, "/execute if score Alice pts matches 10..20 if score Alice pts > Bob pts"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if score = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/execute if score Alice pts < Bob pts"); got != "Test failed" {
		t.Fatalf("/execute if score false = %q, want Test failed", got)
	}

	// /execute in minecraft:the_nether run tp @s 8 64 8 (cross-dimension teleport!)
	if got := ExecuteCommand(srv, alice, "/execute in minecraft:the_nether run tp @s 8 64 8"); !strings.Contains(got, "8.00, 64.00, 8.00") {
		t.Fatalf("/execute in the_nether run tp = %q", got)
	}
	if alice.Dimension() != world.DimensionNether {
		t.Fatalf("alice dimension = %q, want %q", alice.Dimension(), world.DimensionNether)
	}
	if snap := alice.Snapshot(); snap.X != 8 || snap.Y != 64 || snap.Z != 8 {
		t.Fatalf("alice nether pos = (%v, %v, %v), want (8, 64, 8)", snap.X, snap.Y, snap.Z)
	}
}

func TestWorldBlockAndEntityCommandsBatch1(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(256, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.RequestStop() }()

	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: server.OfflineUUID("Alice")}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetPlayerTransform(alice, 0, 70, 0, 0, 0, true)

	// 1. /setblock (replace, keep, destroy)
	if got := ExecuteCommand(srv, alice, "/setblock 5 70 5 minecraft:obsidian"); !strings.Contains(got, "Changed the block at 5, 70, 5") {
		t.Fatalf("/setblock obsidian = %q", got)
	}
	if world.BlockName(srv.Chunks().GetBlock(5, 70, 5)) != "minecraft:obsidian" {
		t.Fatalf("block at (5,70,5) = %s, want minecraft:obsidian", world.BlockName(srv.Chunks().GetBlock(5, 70, 5)))
	}
	if got := ExecuteCommand(srv, alice, "/setblock 5 70 5 minecraft:stone keep"); got != "Could not set the block" {
		t.Fatalf("/setblock keep on non-air = %q, want 'Could not set the block'", got)
	}

	// 2. /fill (replace, hollow, outline, replace with filter)
	if got := ExecuteCommand(srv, alice, "/fill 10 70 10 12 72 12 minecraft:stone hollow"); !strings.Contains(got, "Successfully filled") {
		t.Fatalf("/fill hollow = %q", got)
	}
	if srv.Chunks().GetBlock(11, 71, 11) != world.StateAir {
		t.Fatalf("hollow interior should be air, got %d", srv.Chunks().GetBlock(11, 71, 11))
	}
	if world.BlockName(srv.Chunks().GetBlock(10, 70, 10)) != "minecraft:stone" {
		t.Fatalf("hollow shell should be stone, got %s", world.BlockName(srv.Chunks().GetBlock(10, 70, 10)))
	}
	if got := ExecuteCommand(srv, alice, "/fill 10 70 10 12 72 12 minecraft:obsidian replace minecraft:stone"); !strings.Contains(got, "26") {
		t.Fatalf("/fill replace filter = %q", got)
	}

	// 3. /clone (replace, masked, move)
	if got := ExecuteCommand(srv, alice, "/clone 10 70 10 12 72 12 20 70 20 masked move"); !strings.Contains(got, "26") {
		t.Fatalf("/clone masked move = %q", got)
	}
	if world.BlockName(srv.Chunks().GetBlock(20, 70, 20)) != "minecraft:obsidian" {
		t.Fatalf("cloned destination (20,70,20) = %s, want minecraft:obsidian", world.BlockName(srv.Chunks().GetBlock(20, 70, 20)))
	}
	if srv.Chunks().GetBlock(10, 70, 10) != world.StateAir {
		t.Fatalf("moved source (10,70,10) should be air, got %d", srv.Chunks().GetBlock(10, 70, 10))
	}

	// 4. /fillbiome
	if got := ExecuteCommand(srv, alice, "/fillbiome 0 64 0 7 67 7 minecraft:nether_wastes"); !strings.Contains(got, "biome cell(s) set") {
		t.Fatalf("/fillbiome = %q", got)
	}
	if b := srv.Chunks().GetBiome(0, 64, 0); b != world.BiomeNetherWastes {
		t.Fatalf("GetBiome(0,64,0) = %d, want %d", b, world.BiomeNetherWastes)
	}

	// 5. /xp and /experience (add, set, query)
	if got := ExecuteCommand(srv, alice, "/xp add @s 5 levels"); !strings.Contains(got, "5 experience levels") {
		t.Fatalf("/xp add levels = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/experience query @s levels"); !strings.Contains(got, "5 experience levels") {
		t.Fatalf("/experience query levels = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/xp set @s 20 points"); !strings.Contains(got, "20 experience points") {
		t.Fatalf("/xp set points = %q", got)
	}
	if alice.TotalExperience() != 20 {
		t.Fatalf("alice TotalExperience = %d, want 20", alice.TotalExperience())
	}

	// 6. /summon, /damage, and /kill
	if got := ExecuteCommand(srv, alice, "/summon minecraft:zombie 30 70 30"); !strings.Contains(got, "Summoned new minecraft:zombie") {
		t.Fatalf("/summon zombie = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/damage @e[type=minecraft:zombie,limit=1] 5 generic"); !strings.Contains(got, "Applied 5.0 damage") {
		t.Fatalf("/damage zombie = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/kill @e[type=minecraft:zombie]"); !strings.Contains(got, "Killed") {
		t.Fatalf("/kill zombie = %q", got)
	}
}

func TestCommandsBatch2(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(256, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.RequestStop() }()

	var receivedPkts []int32
	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: server.OfflineUUID("Alice")}, func(id int32, body []byte) error {
		receivedPkts = append(receivedPkts, id)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := srv.RegisterPlayer(server.Profile{Name: "Bob", UUID: server.OfflineUUID("Bob")}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetPlayerTransform(alice, 0, 70, 0, 0, 0, true)
	srv.SetPlayerTransform(bob, 2, 70, 2, 0, 0, true)

	// 1. /playsound, /stopsound, /particle
	if got := ExecuteCommand(srv, alice, "/playsound minecraft:entity.experience_orb.pickup master @s ~ ~ ~ 1 1"); !strings.Contains(got, "Played sound") {
		t.Fatalf("/playsound = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/stopsound @s master minecraft:entity.experience_orb.pickup"); !strings.Contains(got, "Stopped sound") {
		t.Fatalf("/stopsound = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/particle minecraft:flame ~ ~1 ~ 0.1 0.1 0.1 0.05 5 force @s"); !strings.Contains(got, "Displaying particle") {
		t.Fatalf("/particle = %q", got)
	}

	// 2. /tag + @a[tag=...] selector filter
	if got := ExecuteCommand(srv, alice, "/tag @s add vip"); !strings.Contains(got, "Added tag 'vip'") {
		t.Fatalf("/tag add = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/tag @s list"); !strings.Contains(got, "vip") {
		t.Fatalf("/tag list = %q", got)
	}
	targets, err := ResolveTargets(srv, NewCommandContext(srv, alice), "@a[tag=vip]")
	if err != nil || len(targets) != 1 || targets[0].Name() != "Alice" {
		t.Fatalf("ResolveTargets(@a[tag=vip]) = %v, %v", targets, err)
	}
	if got := ExecuteCommand(srv, alice, "/tag @s remove vip"); !strings.Contains(got, "Removed tag 'vip'") {
		t.Fatalf("/tag remove = %q", got)
	}

	// 3. /attribute (base set, modifier add, get, modifier remove)
	if got := ExecuteCommand(srv, alice, "/attribute @s minecraft:max_health base set 30"); !strings.Contains(got, "30.0000") {
		t.Fatalf("/attribute base set = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/attribute @s minecraft:max_health modifier add bonus_hp 10 add_value"); !strings.Contains(got, "Added modifier") {
		t.Fatalf("/attribute modifier add = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/attribute @s minecraft:max_health get"); !strings.Contains(got, "40.0000") {
		t.Fatalf("/attribute get = %q, want 40.0000", got)
	}
	if got := ExecuteCommand(srv, alice, "/attribute @s minecraft:max_health modifier remove bonus_hp"); !strings.Contains(got, "Removed modifier") {
		t.Fatalf("/attribute modifier remove = %q", got)
	}

	// 4. /ride mount & dismount
	ExecuteCommand(srv, alice, "/summon minecraft:oak_boat 1 70 1")
	if got := ExecuteCommand(srv, alice, "/ride @s mount @e[type=minecraft:oak_boat,limit=1]"); !strings.Contains(got, "started riding") {
		t.Fatalf("/ride mount = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/ride @s dismount"); !strings.Contains(got, "stopped riding") {
		t.Fatalf("/ride dismount = %q", got)
	}

	// 5. /spreadplayers
	if got := ExecuteCommand(srv, alice, "/spreadplayers 0 0 2 10 false @a"); !strings.Contains(got, "Spread") {
		t.Fatalf("/spreadplayers = %q", got)
	}

	// 6. /locate (biome, poi, structure)
	srv.SetPlayerTransform(alice, 0, 70, 0, 0, 0, true)
	ExecuteCommand(srv, alice, "/setblock 4 70 4 minecraft:lodestone")
	if got := ExecuteCommand(srv, alice, "/locate poi minecraft:lodestone"); !strings.Contains(got, "[4, 70, 4]") {
		t.Fatalf("/locate poi = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/locate structure minecraft:village_plains"); !strings.Contains(got, "The nearest") {
		t.Fatalf("/locate structure = %q", got)
	}

	// 7. /forceload
	if got := ExecuteCommand(srv, alice, "/forceload add 0 0 16 16"); !strings.Contains(got, "Marked") {
		t.Fatalf("/forceload add = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/forceload query 0 0"); !strings.Contains(got, "is marked for force loading") {
		t.Fatalf("/forceload query = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/forceload remove all"); !strings.Contains(got, "Unmarked all") {
		t.Fatalf("/forceload remove all = %q", got)
	}

	// 8. /tick
	if got := ExecuteCommand(srv, alice, "/tick rate 40"); !strings.Contains(got, "40.0") {
		t.Fatalf("/tick rate = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/tick freeze"); !strings.Contains(got, "frozen") {
		t.Fatalf("/tick freeze = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/tick step 5t"); !strings.Contains(got, "Stepping 5") {
		t.Fatalf("/tick step = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/tick unfreeze"); !strings.Contains(got, "running normally") {
		t.Fatalf("/tick unfreeze = %q", got)
	}

	// 9. /data storage
	if got := ExecuteCommand(srv, alice, "/data merge storage regionio:test {score:42}"); !strings.Contains(got, "Modified") {
		t.Fatalf("/data merge storage = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/data get storage regionio:test score"); !strings.Contains(got, "42") {
		t.Fatalf("/data get storage = %q", got)
	}

	// 10. /ban, /banlist, /pardon, /ban-ip, /pardon-ip, /transfer, /kick
	if got := ExecuteCommand(srv, alice, "/ban GriefUser griefing"); !strings.Contains(got, "Banned GriefUser") {
		t.Fatalf("/ban = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/banlist players"); !strings.Contains(got, "GriefUser") {
		t.Fatalf("/banlist = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/pardon GriefUser"); !strings.Contains(got, "Unbanned GriefUser") {
		t.Fatalf("/pardon = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/ban-ip 192.168.1.99 spam"); !strings.Contains(got, "Banned IP") {
		t.Fatalf("/ban-ip = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/pardon-ip 192.168.1.99"); !strings.Contains(got, "Unbanned IP") {
		t.Fatalf("/pardon-ip = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/transfer play.example.com 25565 @s"); !strings.Contains(got, "Transferring Alice") {
		t.Fatalf("/transfer = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/kick Bob testing kick"); !strings.Contains(got, "Kicked Bob") {
		t.Fatalf("/kick = %q", got)
	}
}




func TestCommandSuggestionsProtocol775(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	alice, err := srv.RegisterPlayer(server.Profile{UUID: [16]byte{11}, Name: "Alice"}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}

	// 1. Completing command name "/gamem" -> ["gamemode"]
	start, length, sugg := ComputeCommandSuggestions(srv, alice, "/gamem")
	if start != 1 || length != 5 || len(sugg) != 1 || sugg[0] != "gamemode" {
		t.Fatalf("ComputeCommandSuggestions('/gamem') = (%d, %d, %v), want (1, 5, ['gamemode'])", start, length, sugg)
	}

	// 2. Completing subcommand "/gamemode sp" -> ["spectator"]
	start, length, sugg = ComputeCommandSuggestions(srv, alice, "/gamemode sp")
	if start != 10 || length != 2 || len(sugg) != 1 || sugg[0] != "spectator" {
		t.Fatalf("ComputeCommandSuggestions('/gamemode sp') = (%d, %d, %v), want (10, 2, ['spectator'])", start, length, sugg)
	}

	// 3. Completing gamerule "/gamerule keep" -> ["keepInventory"]
	start, length, sugg = ComputeCommandSuggestions(srv, alice, "/gamerule keep")
	if start != 10 || length != 4 || len(sugg) != 1 || sugg[0] != "keepInventory" {
		t.Fatalf("ComputeCommandSuggestions('/gamerule keep') = (%d, %d, %v), want (10, 4, ['keepInventory'])", start, length, sugg)
	}

	// 4. Completing player name "/tp Al" -> ["Alice"]
	start, length, sugg = ComputeCommandSuggestions(srv, alice, "/tp Al")
	if start != 4 || length != 2 || len(sugg) != 1 || sugg[0] != "Alice" {
		t.Fatalf("ComputeCommandSuggestions('/tp Al') = (%d, %d, %v), want (4, 2, ['Alice'])", start, length, sugg)
	}

	// 5. Round-trip packet encoding/decoding for ServerboundCommandSuggestionPacket (0x0f) & ClientboundCommandSuggestionsPacket (0x0f).
	sb := EncodeCommandSuggestionSBPacket(42, "/gamemode ")
	id, cmd, err := DecodeCommandSuggestionSBPacket(protocol.NewReader(sb))
	if err != nil || id != 42 || cmd != "/gamemode " {
		t.Fatalf("DecodeCommandSuggestionSBPacket = (%d, %q, %v)", id, cmd, err)
	}
	start, length, sugg = ComputeCommandSuggestions(srv, alice, cmd)
	cb := EncodeCommandSuggestionsPacket(id, start, length, sugg)
	gotID, gotStart, gotLen, gotSugg, err := DecodeCommandSuggestionsPacket(protocol.NewReader(cb))
	if err != nil || gotID != 42 || gotStart != 10 || gotLen != 0 || len(gotSugg) != 4 {
		t.Fatalf("DecodeCommandSuggestionsPacket = (%d, %d, %d, %v, %v)", gotID, gotStart, gotLen, gotSugg, err)
	}
}

func TestCommandsAndGameRulesRemainder26_1_2(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.WorldSeed = 12345
	srv, err := server.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	alice, err := srv.RegisterPlayer(server.Profile{UUID: [16]byte{21}, Name: "Alice"}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer(Alice): %v", err)
	}
	bob, err := srv.RegisterPlayer(server.Profile{UUID: [16]byte{22}, Name: "Bob"}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer(Bob): %v", err)
	}
	_ = srv.GrantOp(alice.Profile)
	_ = srv.TeleportPlayer(alice, 10, 64, 10, 0, 0)
	_ = srv.TeleportPlayer(bob, 20, 64, 20, 0, 0)

	// 1. /setblock, /fill, /clone with strict, #tag filters, SNBT CustomName, and commandModificationBlockLimit gamerule
	if got := ExecuteCommand(srv, alice, `/setblock 10 64 10 minecraft:furnace{CustomName:"HotSmelter"} replace strict`); !strings.Contains(got, "Changed the block at 10, 64, 10") {
		t.Fatalf("/setblock furnace SNBT strict = %q", got)
	}
	if f, ok := srv.FurnaceAt(10, 64, 10); !ok || f.CustomName != "HotSmelter" {
		t.Fatalf("expected furnace CustomName 'HotSmelter', got ok=%v f=%+v", ok, f)
	}
	if got := ExecuteCommand(srv, alice, "/clone 10 64 10 10 64 10 12 64 10 replace normal strict"); !strings.Contains(got, "Successfully cloned 1 block(s)") {
		t.Fatalf("/clone strict = %q", got)
	}
	if f2, ok := srv.FurnaceAt(12, 64, 10); !ok || f2.CustomName != "HotSmelter" {
		t.Fatalf("expected cloned furnace CustomName 'HotSmelter' at (12,64,10), got ok=%v f=%+v", ok, f2)
	}

	_ = ExecuteCommand(srv, alice, "/fill 0 64 0 2 64 0 minecraft:oak_planks strict")
	if got := ExecuteCommand(srv, alice, "/fill 0 64 0 2 64 0 minecraft:stone replace #minecraft:planks strict"); !strings.Contains(got, "Successfully filled 3 block(s)") {
		t.Fatalf("/fill replace #minecraft:planks strict = %q", got)
	}

	_ = ExecuteCommand(srv, alice, "/gamerule commandModificationBlockLimit 4")
	if got := ExecuteCommand(srv, alice, "/fill 0 64 0 4 64 0 minecraft:dirt"); !strings.Contains(got, "Too many blocks in the specified area (maximum 4, specified 5)") {
		t.Fatalf("/fill commandModificationBlockLimit = %q", got)
	}
	_ = ExecuteCommand(srv, alice, "/gamerule commandModificationBlockLimit 32768")

	// 2. /execute subcommands: positioned over, summon, on vehicle/passengers, store, if biome/loaded/data/items/predicate
	_ = ExecuteCommand(srv, alice, "/setblock 30 70 30 minecraft:stone")
	if got := ExecuteCommand(srv, alice, "/execute positioned 30 64 30 positioned over world_surface run setblock ~ ~ ~ minecraft:gold_block"); !strings.Contains(got, "Changed the block at 30, 71, 30") {
		t.Fatalf("/execute positioned over world_surface = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/execute positioned 40 64 40 summon minecraft:pig run tag @s add summoned_pig"); !strings.Contains(got, "Added tag 'summoned_pig'") {
		t.Fatalf("/execute summon = %q", got)
	}
	_ = ExecuteCommand(srv, alice, "/ride Bob mount @e[tag=summoned_pig,limit=1]")
	if got := ExecuteCommand(srv, alice, "/execute as Bob on vehicle run tag @s add ridden_mount"); !strings.Contains(got, "Added tag 'ridden_mount'") {
		t.Fatalf("/execute on vehicle = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/execute as @e[tag=summoned_pig,limit=1] on passengers run tag @s add riding_bob"); !strings.Contains(got, "Added tag 'riding_bob' to Bob") {
		t.Fatalf("/execute on passengers = %q", got)
	}

	_ = ExecuteCommand(srv, alice, "/scoreboard objectives add res dummy")
	if got := ExecuteCommand(srv, alice, "/execute store result score Alice res run return 77"); !strings.Contains(got, "Returned 77") {
		t.Fatalf("/execute store result score = %q", got)
	}
	if sc, ok := srv.GetScore("Alice", "res"); !ok || sc != 77 {
		t.Fatalf("expected Alice score 77, got %d (ok=%v)", sc, ok)
	}
	if got := ExecuteCommand(srv, alice, "/execute store result storage test:store val int 2 run return 15"); !strings.Contains(got, "Returned 15") {
		t.Fatalf("/execute store result storage = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/execute if data storage test:store val"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if data storage = %q", got)
	}
	_ = ExecuteCommand(srv, alice, "/forceload add 10 10")
	if got := ExecuteCommand(srv, alice, "/execute if loaded 10 64 10"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if loaded = %q", got)
	}
	_ = ExecuteCommand(srv, alice, "/give Alice minecraft:diamond_sword 1")
	if got := ExecuteCommand(srv, alice, "/execute if items entity Alice container.* #minecraft:swords"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if items = %q", got)
	}
	_ = ExecuteCommand(srv, alice, "/weather rain 100")
	if got := ExecuteCommand(srv, alice, "/execute if predicate minecraft:is_raining"); !strings.Contains(got, "Test passed") {
		t.Fatalf("/execute if predicate = %q", got)
	}

	// 3. /xp negative add
	_ = ExecuteCommand(srv, alice, "/xp set Alice 10 levels")
	if got := ExecuteCommand(srv, alice, "/xp add Alice -4 levels"); !strings.Contains(got, "Took 4 experience levels") {
		t.Fatalf("/xp add -4 levels = %q", got)
	}
	if alice.ExperienceLevel() != 6 {
		t.Fatalf("expected Alice level 6, got %d", alice.ExperienceLevel())
	}

	// 4. /defaultgamemode, /spectate, /trigger, /rotate, /loot, /place, /random, /worldborder center ~ ~
	if got := ExecuteCommand(srv, alice, "/defaultgamemode adventure"); !strings.Contains(got, "Adventure Mode") || srv.DefaultGameMode() != server.GameModeAdventure {
		t.Fatalf("/defaultgamemode = %q (mode=%d)", got, srv.DefaultGameMode())
	}
	_ = ExecuteCommand(srv, alice, "/gamemode spectator Alice")
	if got := ExecuteCommand(srv, alice, "/spectate Bob Alice"); !strings.Contains(got, "Alice is now spectating Bob") {
		t.Fatalf("/spectate = %q", got)
	}
	_ = ExecuteCommand(srv, alice, "/scoreboard objectives add trig trigger")
	_ = ExecuteCommand(srv, alice, "/scoreboard players enable Bob trig")
	if got := ExecuteCommand(srv, bob, "/trigger trig add 5"); !strings.Contains(got, "Triggered [trig]") {
		t.Fatalf("/trigger by non-op Bob = %q", got)
	}
	if sc, _ := srv.GetScore("Bob", "trig"); sc != 5 {
		t.Fatalf("expected Bob trigger score 5, got %d", sc)
	}
	if got := ExecuteCommand(srv, bob, "/trigger trig add 1"); !strings.Contains(got, "cannot trigger this objective yet") {
		t.Fatalf("expected locked trigger after use, got %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/rotate Bob 90 15"); !strings.Contains(got, "Rotated entity Bob") {
		t.Fatalf("/rotate = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/loot give Bob loot minecraft:entities/zombie"); !strings.Contains(got, "Dropped") {
		t.Fatalf("/loot give = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/place feature minecraft:oak 50 64 50"); !strings.Contains(got, "Placed feature") {
		t.Fatalf("/place feature = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/random reset minecraft:test_seq 99 false false"); !strings.Contains(got, "Reset random sequence") {
		t.Fatalf("/random reset = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/random value 1..10 minecraft:test_seq"); !strings.Contains(got, "Random value:") {
		t.Fatalf("/random value = %q", got)
	}
	if got := ExecuteCommand(srv, alice, "/execute positioned 100 64 -200 run worldborder center ~ ~"); !strings.Contains(got, "100.00, -200.00") {
		t.Fatalf("/execute worldborder center ~ ~ = %q", got)
	}
}

func TestCommandsCreativeInventoryCraftingBookAndTradesParity26_1_2(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = t.TempDir()
	srv, err := server.NewWithCache(cfg, world.NewCache(256, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	type sentPkt struct {
		id   int32
		body []byte
	}
	var alicePkts []sentPkt
	alice, err := srv.RegisterPlayer(server.Profile{UUID: [16]byte{31}, Name: "Alice"}, func(id int32, body []byte) error {
		cp := make([]byte, len(body))
		copy(cp, body)
		alicePkts = append(alicePkts, sentPkt{id: id, body: cp})
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer(Alice): %v", err)
	}
	bob, err := srv.RegisterPlayer(server.Profile{UUID: [16]byte{32}, Name: "Bob"}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer(Bob): %v", err)
	}
	_ = srv.GrantOp(alice.Profile)
	srv.SetPlayerTransform(alice, 0, 70, 0, 0, 0, true)
	srv.SetPlayerTransform(bob, 4, 70, 4, 0, 0, true)

	// 1. Suggestions for /effect, /give, /enchant, /xp, /time, /weather, /difficulty, /gamerule, /tp, /gamemode
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/effect "); len(s) != 2 || s[0] != "clear" || s[1] != "give" {
		t.Fatalf("ComputeCommandSuggestions('/effect ') = %v, want [clear give]", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/effect give Alice minecraft:sp"); len(s) == 0 || s[0] != "minecraft:speed" {
		t.Fatalf("ComputeCommandSuggestions('/effect give Alice minecraft:sp') = %v", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/effect give Alice minecraft:speed inf"); len(s) != 1 || s[0] != "infinite" {
		t.Fatalf("ComputeCommandSuggestions('/effect give ... inf') = %v, want [infinite]", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/give Alice minecraft:diamond_sw"); len(s) == 0 || s[0] != "minecraft:diamond_sword" {
		t.Fatalf("ComputeCommandSuggestions('/give Alice minecraft:diamond_sw') = %v", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/enchant Alice minecraft:sharp"); len(s) != 1 || s[0] != "minecraft:sharpness" {
		t.Fatalf("ComputeCommandSuggestions('/enchant Alice minecraft:sharp') = %v", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/xp "); len(s) != 3 || s[0] != "add" || s[1] != "query" || s[2] != "set" {
		t.Fatalf("ComputeCommandSuggestions('/xp ') = %v, want [add query set]", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/xp add Alice 10 l"); len(s) != 1 || s[0] != "levels" {
		t.Fatalf("ComputeCommandSuggestions('/xp add Alice 10 l') = %v, want [levels]", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/time set n"); len(s) != 2 || s[0] != "night" || s[1] != "noon" {
		t.Fatalf("ComputeCommandSuggestions('/time set n') = %v", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/weather "); len(s) != 3 || s[0] != "clear" || s[1] != "rain" || s[2] != "thunder" {
		t.Fatalf("ComputeCommandSuggestions('/weather ') = %v", s)
	}
	if _, _, s := ComputeCommandSuggestions(srv, alice, "/difficulty p"); len(s) != 1 || s[0] != "peaceful" {
		t.Fatalf("ComputeCommandSuggestions('/difficulty p') = %v", s)
	}

	// 2. Permission checks for non-op Bob vs /execute as Bob run by op Alice
	if got := ExecuteCommand(srv, bob, "/gamemode creative"); !strings.Contains(got, "permission") {
		t.Fatalf("non-op /gamemode = %q", got)
	}
	if got := ExecuteCommand(srv, bob, "/give @s minecraft:diamond 1"); !strings.Contains(got, "permission") {
		t.Fatalf("non-op /give = %q", got)
	}
	if got := ExecuteCommand(srv, alice, `/execute as Bob run give @s minecraft:diamond_chestplate[damage=12,custom_name="BobPlate",enchantments={"minecraft:protection":4},trim={material:"minecraft:amethyst",pattern:"minecraft:silence"}] 1`); !strings.Contains(got, "Bob") {
		t.Fatalf("op /execute as Bob run give = %q", got)
	}
	bobSlot := int(world.HotbarContainerOffset)
	if bob.InventorySlot(bobSlot).ResolvedID() != "minecraft:diamond_chestplate" {
		t.Fatalf("Bob hotbar 0 = %v, want diamond_chestplate", bob.InventorySlot(bobSlot))
	}
	bobMeta := server.GetSlotItemMeta(bob, bobSlot)
	bobTrim, hasBobTrim := server.GetSlotArmorTrim(bob, bobSlot)
	if bobMeta.Damage != 12 || bobMeta.CustomName != "BobPlate" || bobMeta.EnchantmentLevel("minecraft:protection") != 4 || !hasBobTrim || bobTrim.Pattern != "minecraft:silence" {
		t.Fatalf("Bob chestplate meta=%+v trim=%+v", bobMeta, bobTrim)
	}

	// Verify /give sends PlayContainerSetSlot with full ItemMeta & ArmorTrim components on wire
	alicePkts = nil
	if got := ExecuteCommand(srv, alice, `/give @s minecraft:diamond_sword[damage=7,custom_name="Blade",enchantments={"minecraft:sharpness":5}] 1`); !strings.Contains(got, "Alice") {
		t.Fatalf("/give Alice sword = %q", got)
	}
	foundSetSlotWithMeta := false
	for _, p := range alicePkts {
		if p.id == protocol.PlayContainerSetSlot {
			r := protocol.NewReader(p.body)
			_, _ = r.VarInt() // containerID
			_, _ = r.VarInt() // stateID
			_, _ = r.Uint16() // slot
			st, meta, _, err := server.ReadSlotWithArmorTrim(r)
			if err == nil && st.ResolvedID() == "minecraft:diamond_sword" && meta.Damage == 7 && meta.CustomName == "Blade" && meta.EnchantmentLevel("minecraft:sharpness") == 5 {
				foundSetSlotWithMeta = true
				break
			}
		}
	}
	if !foundSetSlotWithMeta {
		t.Fatal("expected /give to send PlayContainerSetSlot carrying damage, custom_name, and enchantments components")
	}

	// 3. Creative inventory (ServerboundSetCreativeModeSlotPacket):
	//    - Creative tab / Saved Hotbar item with components (ItemMeta + ArmorTrim) in slot 37
	//    - Dropping item outside creative inventory (slot = -1) spawns item entity
	//    - Rejected when in Survival mode
	_ = srv.SetPlayerGameMode(alice, server.GameModeCreative)
	alicePkts = nil
	creativePkt := server.EncodeCreativeSlotPacket(
		int16(world.HotbarContainerOffset+1),
		world.NewNamedItemStack("minecraft:netherite_helmet", 1),
		server.ItemMeta{Damage: 3, CustomName: "SavedCrown", Enchantments: map[string]int{"minecraft:unbreaking": 3}},
		server.ArmorTrim{Material: "minecraft:gold", Pattern: "minecraft:ward"},
		"",
	)
	slot, st, accepted, err := srv.HandleSetCreativeModeSlot(alice, protocol.NewReader(creativePkt))
	if err != nil || !accepted || slot != int(world.HotbarContainerOffset+1) || st.ResolvedID() != "minecraft:netherite_helmet" {
		t.Fatalf("HandleSetCreativeModeSlot(creative) = (%d, %v, %v, %v)", slot, st, accepted, err)
	}
	gotCreativeMeta := server.GetSlotItemMeta(alice, slot)
	gotCreativeTrim, hasCreativeTrim := server.GetSlotArmorTrim(alice, slot)
	if gotCreativeMeta.CustomName != "SavedCrown" || gotCreativeMeta.EnchantmentLevel("minecraft:unbreaking") != 3 || !hasCreativeTrim || gotCreativeTrim.Pattern != "minecraft:ward" {
		t.Fatalf("creative slot meta=%+v trim=%+v", gotCreativeMeta, gotCreativeTrim)
	}
	planksPkt := server.EncodeCreativeSlotPacket(int16(world.HotbarContainerOffset+2), world.NewNamedItemStack("minecraft:oak_planks", 16), server.ItemMeta{}, server.ArmorTrim{}, "")
	_, _, planksAccepted, err := srv.HandleSetCreativeModeSlot(alice, protocol.NewReader(planksPkt))
	if err != nil || !planksAccepted || !alice.HasUnlockedRecipe("minecraft:crafting_table") {
		t.Fatalf("expected creative slot placement of oak_planks to unlock minecraft:crafting_table (accepted=%v err=%v)", planksAccepted, err)
	}

	// Creative drop (slot == -1) spawns item entity in world
	dropPkt := server.EncodeCreativeSlotPacket(-1, world.NewNamedItemStack("minecraft:emerald", 8), server.ItemMeta{}, server.ArmorTrim{}, "")
	_, droppedSt, dropAccepted, err := srv.HandleSetCreativeModeSlot(alice, protocol.NewReader(dropPkt))
	if err != nil || !dropAccepted || droppedSt.Count != 8 {
		t.Fatalf("HandleSetCreativeModeSlot(slot=-1) = (%v, %v, %v)", droppedSt, dropAccepted, err)
	}

	// Survival mode rejects ServerboundSetCreativeModeSlotPacket
	_ = srv.SetPlayerGameMode(alice, server.GameModeSurvival)
	survPkt := server.EncodeCreativeSlotPacket(int16(world.HotbarContainerOffset+3), world.NewNamedItemStack("minecraft:bedrock", 64), server.ItemMeta{}, server.ArmorTrim{}, "")
	_, _, survAccepted, _ := srv.HandleSetCreativeModeSlot(alice, protocol.NewReader(survPkt))
	if survAccepted || !alice.InventorySlot(int(world.HotbarContainerOffset+3)).IsEmpty() {
		t.Fatal("expected HandleSetCreativeModeSlot to be rejected in Survival mode")
	}

	// 4. Crafting book: PlaceRecipe (2x2 craft + ghost recipe when missing ingredients)
	dispID, ok := server.DisplayIDForRecipe("minecraft:crafting_table")
	if !ok {
		t.Fatal("DisplayIDForRecipe(minecraft:crafting_table) not found")
	}
	if err := srv.HandlePlaceRecipe(alice, 0, dispID, false); err != nil {
		t.Fatalf("HandlePlaceRecipe(crafting_table): %v", err)
	}
	if alice.InventorySlot(0).ResolvedID() != "minecraft:crafting_table" {
		t.Fatalf("expected 2x2 craft result minecraft:crafting_table in slot 0, got %v", alice.InventorySlot(0))
	}
	// Missing ingredient -> PlayPlaceGhostRecipe (0x3f)
	srv.UnlockRecipesByNames(alice, []string{"minecraft:flint_and_steel"})
	ghostDispID, ok := server.DisplayIDForRecipe("minecraft:flint_and_steel")
	if !ok {
		t.Fatal("DisplayIDForRecipe(minecraft:flint_and_steel) not found")
	}
	alicePkts = nil
	if err := srv.HandlePlaceRecipe(alice, 0, ghostDispID, false); err != nil {
		t.Fatalf("HandlePlaceRecipe(flint_and_steel ghost): %v", err)
	}
	foundGhost := false
	for _, p := range alicePkts {
		if p.id == protocol.PlayPlaceGhostRecipe {
			foundGhost = true
			break
		}
	}
	if !foundGhost {
		t.Fatal("expected PlayPlaceGhostRecipe (0x3f) when ingredients are missing")
	}

	// 5. Villager & Wandering Trader trades: offer sync, reputation/Hero discount, XP orbs, and container stateID/carried sync
	vID, err := srv.SpawnVillager(2, 70, 2, "minecraft:farmer", 1)
	if err != nil || vID <= 0 {
		t.Fatalf("SpawnVillager failed: id=%d err=%v", vID, err)
	}
	srv.AddVillagerGossip(vID, alice.Profile.UUID, server.GossipMajorPositive, 20)
	_ = ExecuteCommand(srv, alice, "/effect give @s minecraft:hero_of_the_village 30 0")
	alicePkts = nil
	cid, err := srv.OpenMerchant(alice, vID)
	if err != nil || cid <= 0 {
		t.Fatalf("OpenMerchant: cid=%d err=%v", cid, err)
	}
	vs, ok := srv.VillagerState(vID)
	if !ok || len(vs.Offers) == 0 {
		t.Fatal("expected villager to have trade offers")
	}
	offer0 := vs.Offers[0]
	if offer0.SpecialPriceDiff >= 0 && offer0.BaseCostA.Count > 1 {
		t.Fatalf("expected negative SpecialPriceDiff from gossip + Hero of the Village, got %d", offer0.SpecialPriceDiff)
	}
	// Put required payment items into Alice's inventory, select trade 0, and click result slot 2
	costA := offer0.AdjustedCostA()
	alice.SetInventorySlot(9, world.NewItemStack(costA.ResolvedItemID(), 64))
	if !offer0.CostB.IsEmpty() {
		alice.SetInventorySlot(10, world.NewItemStack(offer0.CostB.ResolvedItemID(), 64))
	}
	if err := srv.SelectMerchantTrade(alice, 0); err != nil {
		t.Fatalf("SelectMerchantTrade: %v", err)
	}
	alicePkts = nil
	if err := srv.HandleContainerClick(alice, cid, server.MerchantSlotResult, 0, server.ContainerInputPickup); err != nil {
		t.Fatalf("HandleContainerClick(MerchantSlotResult): %v", err)
	}
	if alice.CarriedItem().ResolvedItemID() != offer0.Result.ResolvedItemID() {
		t.Fatalf("carried item after trade = %v, want %v", alice.CarriedItem(), offer0.Result)
	}
	foundContentSync := false
	foundOffersUpdate := false
	foundXPOrbSpawn := false
	for _, p := range alicePkts {
		if p.id == protocol.PlayContainerSetContent {
			r := protocol.NewReader(p.body)
			gotCID, _ := r.VarInt()
			gotStateID, _ := r.VarInt()
			if gotCID == cid && gotStateID > 0 {
				foundContentSync = true
			}
		}
		if p.id == server.PlayMerchantOffersCB {
			foundOffersUpdate = true
		}
		if p.id == protocol.PlayAddEntity {
			foundXPOrbSpawn = true
		}
	}
	if !foundContentSync {
		t.Fatal("expected PlayContainerSetContent with valid containerId and stateId after trade click")
	}
	if !foundOffersUpdate {
		t.Fatal("expected PlayMerchantOffersCB (0x34) after completing villager trade")
	}
	if !foundXPOrbSpawn {
		t.Fatal("expected experience orb entity spawn (PlayAddEntity) after completing villager trade")
	}
}

func TestEffectXPGameRuleAttributeAndDamageCommandsParity(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = t.TempDir()
	srv, err := server.NewWithCache(cfg, world.NewCache(256, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	alice, err := srv.RegisterPlayer(server.Profile{UUID: [16]byte{41}, Name: "Alice"}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer(Alice): %v", err)
	}
	_ = srv.GrantOp(alice.Profile)
	_ = srv.SetPlayerGameMode(alice, server.GameModeSurvival)
	srv.SetPlayerTransform(alice, 0, 65, 0, 0, 0, true)

	// 1. /effect give and /effect clear
	out := ExecuteCommand(srv, alice, "/effect give @s minecraft:speed 30 1")
	if !alice.HasPlayerEffect(server.EffectSpeed) {
		t.Fatalf("expected /effect give to apply speed, out=%q", out)
	}
	_ = ExecuteCommand(srv, alice, "/effect clear @s minecraft:speed")
	if alice.HasPlayerEffect(server.EffectSpeed) {
		t.Fatal("expected /effect clear to remove speed")
	}

	// 2. /xp add / set / query
	_ = ExecuteCommand(srv, alice, "/xp set @s 5 levels")
	if alice.ExperienceLevel() != 5 {
		t.Fatalf("expected level 5 after /xp set, got %d", alice.ExperienceLevel())
	}
	baseXP := alice.TotalExperience()
	_ = ExecuteCommand(srv, alice, "/xp add @s 20 points")
	if alice.TotalExperience() <= baseXP {
		t.Fatalf("expected total XP > %d after /xp add 20 points, got %d", baseXP, alice.TotalExperience())
	}
	qOut := ExecuteCommand(srv, alice, "/xp query @s levels")
	if !strings.Contains(qOut, "5") && !strings.Contains(qOut, "6") {
		t.Fatalf("expected /xp query levels to report 5 or 6, got %q", qOut)
	}

	// 3. /gamerule query and set (keepInventory, doImmediateRespawn)
	_ = ExecuteCommand(srv, alice, "/gamerule keepInventory true")
	if !srv.KeepInventory() {
		t.Fatal("expected keepInventory=true after /gamerule keepInventory true")
	}
	_ = ExecuteCommand(srv, alice, "/gamerule doImmediateRespawn true")
	if !srv.DoImmediateRespawn() {
		t.Fatal("expected doImmediateRespawn=true after /gamerule doImmediateRespawn true")
	}

	// 4. /attribute base set and modifier add/value get
	_ = ExecuteCommand(srv, alice, "/attribute @s minecraft:knockback_resistance base set 0.2")
	_ = ExecuteCommand(srv, alice, "/attribute @s minecraft:knockback_resistance modifier add test:kb_bonus 0.3 add_value")
	if math.Abs(srv.PlayerKnockbackResistance(alice)-0.5) > 1e-6 {
		t.Fatalf("expected PlayerKnockbackResistance = 0.5 from base+modifier, got %v", srv.PlayerKnockbackResistance(alice))
	}

	// 5. /damage with physical cause ("mob") respects worn armor defense & toughness, while "out_of_world" bypasses armor
	alice.SetInventorySlot(server.ArmorSlotHead, world.NewNamedItemStack("minecraft:diamond_helmet", 1))
	alice.SetInventorySlot(server.ArmorSlotChest, world.NewNamedItemStack("minecraft:diamond_chestplate", 1))
	alice.SetInventorySlot(server.ArmorSlotLegs, world.NewNamedItemStack("minecraft:diamond_leggings", 1))
	alice.SetInventorySlot(server.ArmorSlotFeet, world.NewNamedItemStack("minecraft:diamond_boots", 1))
	srv.HealPlayer(alice, 20.0)
	_ = ExecuteCommand(srv, alice, "/damage @s 3.0 mob")
	// Full diamond armor reduces 3.0 mob damage to 0.69 -> HP = 19.31.
	if math.Abs(float64(alice.Health()-19.31)) > 1e-2 {
		t.Fatalf("expected /damage @s 3.0 mob with full diamond armor to leave HP=19.31, got %v", alice.Health())
	}
}

func TestIssue21ExecuteDataFunctionScheduleScoreboardAndDimensionPlayerData(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = t.TempDir()
	srv, err := server.NewWithCache(cfg, world.NewCache(256, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	var sentPkts []int32
	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: [16]byte{21}}, func(pktID int32, _ []byte) error {
		sentPkts = append(sentPkts, pktID)
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.GrantOp(alice.Profile)
	_ = srv.SetPlayerGameMode(alice, server.GameModeSurvival)
	srv.SetPlayerTransform(alice, 0, 65, 0, 0, 0, true)

	// 1. Dimension change & Respawn packets (Respawn, GameEvent, PlayerPosition, SetEntityData, UpdateAttributes, UpdateMobEffect, SetExperience, SetHealth)
	_ = srv.SetPlayerExperience(alice, 7, 100, 0.5)
	_ = srv.ApplyPlayerEffect(alice, server.NewStatusEffectInstance(server.EffectSpeed, 200, 0))
	sentPkts = nil
	if err := srv.ChangePlayerDimension(alice, world.DimensionNether, 12, 64, 12, 90, 0); err != nil {
		t.Fatalf("ChangePlayerDimension: %v", err)
	}
	hasPkt := func(id int32) bool {
		for _, p := range sentPkts {
			if p == id {
				return true
			}
		}
		return false
	}
	for _, wantID := range []int32{
		protocol.PlayRespawn,
		protocol.PlayGameEvent,
		protocol.PlayPlayerPosition,
		protocol.PlaySetEntityData,
		protocol.PlayUpdateAttributes,
		protocol.PlayUpdateMobEffect,
		protocol.PlaySetExperience,
		protocol.PlaySetHealth,
	} {
		if !hasPkt(wantID) {
			t.Fatalf("ChangePlayerDimension missing packet 0x%02x in %v", wantID, sentPkts)
		}
	}
	_ = srv.ChangePlayerDimension(alice, world.DimensionOverworld, 0, 65, 0, 0, 0)

	// 2. /data (get with scale, nested paths, merge, modify set/merge/append/prepend/insert/from/string, remove on storage, entity, block)
	_ = ExecuteCommand(srv, alice, "/data merge storage test:bag {stats:{score:12,label:\"hello_world\"},items:[1,2]}")
	out := ExecuteCommand(srv, alice, "/data get storage test:bag stats.score 10")
	if !strings.Contains(out, "120") {
		t.Fatalf("expected scaled /data get 12*10=120, got %q", out)
	}
	_ = ExecuteCommand(srv, alice, "/data modify storage test:bag items append value 3")
	_ = ExecuteCommand(srv, alice, "/data modify storage test:bag items prepend value 0")
	_ = ExecuteCommand(srv, alice, "/data modify storage test:bag items insert 2 value 99")
	out = ExecuteCommand(srv, alice, "/data get storage test:bag items[2]")
	if !strings.Contains(out, "99") {
		t.Fatalf("expected items[2] == 99 after insert, got %q", out)
	}
	_ = ExecuteCommand(srv, alice, "/data modify storage test:bag copied set from storage test:bag stats.score")
	out = ExecuteCommand(srv, alice, "/data get storage test:bag copied")
	if !strings.Contains(out, "12") {
		t.Fatalf("expected copied == 12 from /data modify ... from, got %q", out)
	}
	_ = ExecuteCommand(srv, alice, "/data modify storage test:bag sliced set string storage test:bag stats.label 0 5")
	out = ExecuteCommand(srv, alice, "/data get storage test:bag sliced")
	if !strings.Contains(out, "hello") || strings.Contains(out, "world") {
		t.Fatalf("expected sliced == \"hello\", got %q", out)
	}
	_ = ExecuteCommand(srv, alice, "/data remove storage test:bag stats.label")
	out = ExecuteCommand(srv, alice, "/data get storage test:bag stats.label")
	if !strings.Contains(out, "Found no elements") {
		t.Fatalf("expected removed path to be missing, got %q", out)
	}

	// /data on entity syncs Health and Tags
	_ = ExecuteCommand(srv, alice, "/summon minecraft:pig 2 65 2 {Health:6.0f}")
	out = ExecuteCommand(srv, alice, "/data get entity @e[type=pig,limit=1] Health 2")
	if !strings.Contains(out, "12") {
		t.Fatalf("expected pig Health 6.0 * 2 = 12, got %q", out)
	}
	_ = ExecuteCommand(srv, alice, "/data merge entity @e[type=pig,limit=1] {Health:4.0f}")
	out = ExecuteCommand(srv, alice, "/data get entity @e[type=pig,limit=1] Health")
	if !strings.Contains(out, "4") {
		t.Fatalf("expected pig Health updated to 4.0f, got %q", out)
	}

	// 3. /execute on (attacker, target, leasher, owner, origin)
	pigs, _ := ResolveTargets(srv, NewCommandContext(srv, alice), "@e[type=pig,limit=1]")
	if len(pigs) != 1 {
		t.Fatalf("expected 1 pig entity")
	}
	pigID := pigs[0].EntityID()
	_ = ExecuteCommand(srv, alice, "/damage @e[type=pig,limit=1] 1.0 generic by @s")
	srv.SetEntityTarget(pigID, alice.EntityID)
	srv.SetEntityOwner(pigID, alice.EntityID)
	srv.SetEntityOrigin(pigID, alice.EntityID)
	_ = srv.LeashMobToPlayer(alice, pigID)

	for _, rel := range []string{"attacker", "target", "leasher", "owner", "origin"} {
		cmd := "/execute as @e[type=pig,limit=1] on " + rel + " run tag @s add rel_" + rel
		_ = ExecuteCommand(srv, alice, cmd)
		if !srv.HasPlayerTag(alice, "rel_"+rel) {
			t.Fatalf("expected /execute on %s to resolve Alice and add tag rel_%s", rel, rel)
		}
	}

	// 4. /function (including macros and /return) and /schedule
	srv.RegisterFunction("test:inc_score", []string{
		"/scoreboard objectives add fn_obj dummy",
		"/scoreboard players add Alice fn_obj 5",
		"/return 42",
	})
	_ = ExecuteCommand(srv, alice, "/scoreboard objectives add fn_ret dummy")
	_ = ExecuteCommand(srv, alice, "/execute store result score Alice fn_ret run function test:inc_score")
	if sc, _ := srv.GetScore("Alice", "fn_obj"); sc != 5 {
		t.Fatalf("expected fn_obj score = 5 after function, got %d", sc)
	}
	if retSc, _ := srv.GetScore("Alice", "fn_ret"); retSc != 42 {
		t.Fatalf("expected stored return value = 42 from function, got %d", retSc)
	}
	// /execute if function
	_ = ExecuteCommand(srv, alice, "/execute if function test:inc_score run scoreboard players add Alice fn_obj 10")
	if sc, _ := srv.GetScore("Alice", "fn_obj"); sc != 20 {
		t.Fatalf("expected fn_obj score = 20 after /execute if function, got %d", sc)
	}
	// Macro function with inline compound & with storage
	srv.RegisterFunction("test:macro_add", []string{
		"$/scoreboard players add $(holder) fn_obj $(delta)",
	})
	_ = ExecuteCommand(srv, alice, "/function test:macro_add {holder:\"Alice\",delta:7}")
	if sc, _ := srv.GetScore("Alice", "fn_obj"); sc != 27 {
		t.Fatalf("expected fn_obj score = 27 after macro function, got %d", sc)
	}
	_ = ExecuteCommand(srv, alice, "/data merge storage test:margs {holder:\"Alice\",delta:3}")
	_ = ExecuteCommand(srv, alice, "/function test:macro_add with storage test:margs")
	if sc, _ := srv.GetScore("Alice", "fn_obj"); sc != 30 {
		t.Fatalf("expected fn_obj score = 30 after macro function with storage, got %d", sc)
	}

	// /schedule function and /schedule clear
	_ = ExecuteCommand(srv, alice, "/schedule function test:inc_score 10t")
	if len(srv.ScheduledFunctions()) != 1 {
		t.Fatalf("expected 1 scheduled function, got %d", len(srv.ScheduledFunctions()))
	}
	_ = ExecuteCommand(srv, alice, "/schedule clear test:inc_score")
	if len(srv.ScheduledFunctions()) != 0 {
		t.Fatalf("expected 0 scheduled functions after /schedule clear, got %d", len(srv.ScheduledFunctions()))
	}
	_ = ExecuteCommand(srv, alice, "/schedule function test:inc_score 5t replace")
	srv.AdvanceWorldTicks(5)
	if sc, _ := srv.GetScore("Alice", "fn_obj"); sc != 35 {
		t.Fatalf("expected scheduled function to run after 5 ticks (score=35), got %d", sc)
	}
}

func TestIssue30AllCommandsSelectorsPermissionsAndSuggestions(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = t.TempDir()
	srv, err := server.NewWithCache(cfg, world.NewCache(256, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	alice, err := srv.RegisterPlayer(server.Profile{Name: "Alice", UUID: [16]byte{30}}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(Alice): %v", err)
	}
	bob, err := srv.RegisterPlayer(server.Profile{Name: "Bob", UUID: [16]byte{31}}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(Bob): %v", err)
	}
	_ = srv.GrantOp(alice.Profile)
	_ = srv.SetPlayerGameMode(alice, server.GameModeSurvival)
	_ = srv.SetPlayerGameMode(bob, server.GameModeSurvival)
	srv.SetPlayerTransform(alice, 0, 65, 0, 0, 0, true)
	srv.SetPlayerTransform(bob, 4, 65, 4, 0, 0, true)

	// 1. Operator levels & permissions: non-op (level 0) cannot run level-2/3/4 commands
	if out := ExecuteCommand(srv, bob, "/give @s minecraft:diamond 1"); !strings.Contains(strings.ToLower(out), "permission") {
		t.Fatalf("expected non-op Bob to be denied /give, got %q", out)
	}
	// Grant Bob op via Alice (level 4), then set Bob's op level to 2: Bob can run /give (level 2)
	_ = ExecuteCommand(srv, alice, "/op Bob")
	srv.SetOps([]server.OpEntry{
		{Name: "Alice", Level: 4},
		{Name: "Bob", Level: 2},
	})
	if out := ExecuteCommand(srv, bob, "/give @s minecraft:emerald 4"); !strings.Contains(out, "Gave 4") {
		t.Fatalf("expected op-level-2 Bob to run /give, got %q", out)
	}

	// 2. Verify all 17 commands from Issue #30:
	// /give, /summon, /fill, /clone, /tp, /effect, /enchant, /attribute,
	// /loot, /place, /random, /tick, /time, /weather, /whitelist, /ban, /op
	_ = ExecuteCommand(srv, alice, "/give @a[distance=..50,limit=2,sort=nearest] minecraft:diamond_sword 1")
	if alice.InventorySlot(world.HotbarContainerOffset).ResolvedID() != "minecraft:diamond_sword" {
		t.Fatalf("expected Alice slot 0 = diamond_sword, got %s", alice.InventorySlot(world.HotbarContainerOffset).ResolvedID())
	}

	_ = ExecuteCommand(srv, alice, "/enchant @s minecraft:sharpness 5")
	if lvl := server.GetSlotItemMeta(alice, world.HotbarContainerOffset).EnchantmentLevel("minecraft:sharpness"); lvl != 5 {
		t.Fatalf("expected sharpness 5 after /enchant, got %d", lvl)
	}

	_ = ExecuteCommand(srv, alice, "/effect give @s minecraft:speed 30 1 true")
	if !alice.HasPlayerEffect(server.EffectSpeed) {
		t.Fatal("expected Speed effect after /effect give")
	}

	_ = ExecuteCommand(srv, alice, "/attribute @s minecraft:max_health base set 24")
	if out := ExecuteCommand(srv, alice, "/attribute @s minecraft:max_health base get"); !strings.Contains(out, "24") {
		t.Fatalf("expected /attribute base get to report 24, got %q", out)
	}

	_ = ExecuteCommand(srv, alice, "/summon minecraft:zombie 12 65 12 {CustomName:\"Zed\"}")
	zombies, err := ResolveTargets(srv, NewCommandContext(srv, alice), "@e[type=minecraft:zombie,distance=..30]")
	if err != nil || len(zombies) == 0 {
		t.Fatalf("expected @e[type=minecraft:zombie] to resolve summoned zombie, got len=%d err=%v", len(zombies), err)
	}

	_ = ExecuteCommand(srv, alice, "/fill 0 70 0 2 70 2 minecraft:gold_block")
	_ = ExecuteCommand(srv, alice, "/clone 0 70 0 2 70 2 10 70 10 replace force")
	if got := world.BlockName(srv.Chunks().GetBlock(11, 70, 11)); got != "minecraft:gold_block" {
		t.Fatalf("expected cloned block at (11,70,11) = minecraft:gold_block, got %s", got)
	}

	_ = ExecuteCommand(srv, alice, "/tp @s 15 66 15 90 0")
	if snap := alice.Snapshot(); int(snap.X) != 15 || int(snap.Y) != 66 || int(snap.Z) != 15 {
		t.Fatalf("expected Alice teleported to (15,66,15), got (%v,%v,%v)", snap.X, snap.Y, snap.Z)
	}

	if out := ExecuteCommand(srv, alice, "/loot give @s loot minecraft:chests/simple_dungeon"); !strings.Contains(out, "Dropped") && !strings.Contains(out, "Gave") {
		t.Fatalf("unexpected /loot give output: %q", out)
	}
	if out := ExecuteCommand(srv, alice, "/place feature minecraft:oak 20 65 20"); !strings.Contains(out, "Placed") {
		t.Fatalf("unexpected /place feature output: %q", out)
	}
	if out := ExecuteCommand(srv, alice, "/random value 1..6"); !strings.Contains(out, "Random value") {
		t.Fatalf("unexpected /random value output: %q", out)
	}
	_ = ExecuteCommand(srv, alice, "/tick rate 20")
	_ = ExecuteCommand(srv, alice, "/time set noon")
	_ = ExecuteCommand(srv, alice, "/weather clear 6000")
	_ = ExecuteCommand(srv, alice, "/whitelist add Bob")
	if !srv.IsWhitelisted("Bob") {
		t.Fatal("expected Bob whitelisted after /whitelist add Bob")
	}
	_ = ExecuteCommand(srv, alice, "/ban Griefer99 Griefing")
	if _, banned := srv.IsPlayerBanned("Griefer99"); !banned {
		t.Fatal("expected Griefer99 banned after /ban")
	}

	// 3. Command suggestions (ComputeCommandSuggestions) for Issue #30 commands
	suggestionCases := []struct {
		input string
		want  string
	}{
		{"/summon minecraft:z", "minecraft:zombie"},
		{"/fill ~ ~ ~ ~ ~ ~ minecraft:stone h", "hollow"},
		{"/clone ~ ~ ~ ~ ~ ~ ~ ~ ~ m", "masked"},
		{"/attribute Alice minecraft:m", "minecraft:max_health"},
		{"/attribute Alice minecraft:max_health b", "base"},
		{"/attribute Alice minecraft:max_health base s", "set"},
		{"/advancement g", "grant"},
		{"/enchant Alice minecraft:s", "minecraft:sharpness"},
		{"/effect give Alice minecraft:s", "minecraft:speed"},
		{"/loot g", "give"},
		{"/place f", "feature"},
		{"/random r", "roll"},
		{"/tick f", "freeze"},
		{"/time s", "set"},
		{"/weather t", "thunder"},
		{"/whitelist r", "reload"},
	}
	for _, tc := range suggestionCases {
		_, _, got := ComputeCommandSuggestions(srv, alice, tc.input)
		found := false
		for _, s := range got {
			if s == tc.want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("ComputeCommandSuggestions(%q) = %v, missing %q", tc.input, got, tc.want)
		}
	}
}

func TestHandleChatCommandRateLimit(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	sess, err := srv.RegisterPlayer(server.Profile{UUID: server.OfflineUUID("Spammer"), Name: "Spammer"}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}

	cServer, cClient := net.Pipe()
	defer cServer.Close()
	defer cClient.Close()
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := cClient.Read(buf); err != nil {
				return
			}
		}
	}()

	conn := NewConn(cServer)
	defer conn.Close()
	conn.SetState(protocol.StatePlay)
	conn.Profile = sess.Profile

	h := &handler{
		conn:          conn,
		srv:           srv,
		session:       sess,
		chatRateLimit: true,
	}

	// First 10 rapid commands reach 200 spam points and must be accepted.
	for i := 0; i < 10; i++ {
		w := protocol.NewWriter(16)
		w.String("seed")
		if err := h.handleChatCommand(protocol.Packet{ID: protocol.PlayChatCommand, Data: w.Bytes()}); err != nil {
			t.Fatalf("command #%d unexpectedly rejected: %v", i+1, err)
		}
	}

	// 11th rapid command exceeds 200 spam points and must disconnect with ErrChatSpamDisconnect.
	w := protocol.NewWriter(16)
	w.String("seed")
	if err := h.handleChatCommand(protocol.Packet{ID: protocol.PlayChatCommand, Data: w.Bytes()}); !errors.Is(err, ErrChatSpamDisconnect) {
		t.Fatalf("11th rapid command err = %v, want ErrChatSpamDisconnect", err)
	}

	// Signed chat commands must enforce the exact same chat rate limit.
	hSigned := &handler{
		conn:          conn,
		srv:           srv,
		session:       sess,
		chatRateLimit: true,
	}
	buildSignedSeed := func() []byte {
		sw := protocol.NewWriter(32)
		sw.String("seed")
		sw.Int64(1)  // timestamp
		sw.Int64(0)  // salt
		sw.VarInt(0) // argument signatures
		sw.VarInt(0) // message count
		sw.Raw([]byte{0, 0, 0})
		sw.Byte(0) // checksum
		return sw.Bytes()
	}
	for i := 0; i < 10; i++ {
		if err := hSigned.handleChatCommand(protocol.Packet{ID: protocol.PlayChatCommandSigned, Data: buildSignedSeed()}); err != nil {
			t.Fatalf("signed command #%d unexpectedly rejected: %v", i+1, err)
		}
	}
	if err := hSigned.handleChatCommand(protocol.Packet{ID: protocol.PlayChatCommandSigned, Data: buildSignedSeed()}); !errors.Is(err, ErrChatSpamDisconnect) {
		t.Fatalf("11th signed rapid command err = %v, want ErrChatSpamDisconnect", err)
	}

	// Operators bypass disconnect.spam matching vanilla ServerGamePacketListenerImpl.detectRateSpam.
	opSess, err := srv.RegisterPlayer(server.Profile{UUID: server.OfflineUUID("OpSpammer"), Name: "OpSpammer"}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer(OpSpammer): %v", err)
	}
	if err := srv.GrantOp(opSess.Profile); err != nil {
		t.Fatalf("GrantOp(OpSpammer): %v", err)
	}
	hOp := &handler{
		conn:          conn,
		srv:           srv,
		session:       opSess,
		chatRateLimit: true,
	}
	for i := 0; i < 15; i++ {
		w := protocol.NewWriter(16)
		w.String("seed")
		if err := hOp.handleChatCommand(protocol.Packet{ID: protocol.PlayChatCommand, Data: w.Bytes()}); err != nil {
			t.Fatalf("op unsigned command #%d unexpectedly rejected: %v", i+1, err)
		}
		if err := hOp.handleChatCommand(protocol.Packet{ID: protocol.PlayChatCommandSigned, Data: buildSignedSeed()}); err != nil {
			t.Fatalf("op signed command #%d unexpectedly rejected: %v", i+1, err)
		}
	}
}

func TestCommandTreeDispatchAndSuggestionsSync(t *testing.T) {
	nodes, rootIdx := DefaultCommandTree()
	if rootIdx < 0 || int(rootIdx) >= len(nodes) {
		t.Fatalf("rootIdx = %d out of range [0, %d)", rootIdx, len(nodes))
	}
	root := nodes[rootIdx]

	// Verify allVanillaCommandNames is sorted and duplicate-free.
	avnSet := make(map[string]bool, len(allVanillaCommandNames))
	for i, name := range allVanillaCommandNames {
		if avnSet[name] {
			t.Fatalf("duplicate entry %q in allVanillaCommandNames", name)
		}
		if i > 0 && allVanillaCommandNames[i-1] >= name {
			t.Fatalf("allVanillaCommandNames not strictly sorted at %q -> %q", allVanillaCommandNames[i-1], name)
		}
		avnSet[name] = true
	}

	// Verify DefaultCommandTree root literals match allVanillaCommandNames 1:1.
	treeSet := make(map[string]bool, len(root.Children))
	for _, childIdx := range root.Children {
		if childIdx < 0 || int(childIdx) >= len(nodes) {
			t.Fatalf("root child index %d out of range", childIdx)
		}
		child := nodes[childIdx]
		if child.Flags&CommandNodeTypeMask != CommandNodeLiteral {
			t.Fatalf("root child %d (%q) is not a literal node (flags=%#x)", childIdx, child.Name, child.Flags)
		}
		if treeSet[child.Name] {
			t.Fatalf("duplicate root command literal %q in DefaultCommandTree", child.Name)
		}
		treeSet[child.Name] = true
		if !avnSet[child.Name] {
			t.Errorf("command %q is in DefaultCommandTree but missing from allVanillaCommandNames", child.Name)
		}
	}
	for _, name := range allVanillaCommandNames {
		if !treeSet[name] {
			t.Errorf("command %q is in allVanillaCommandNames but missing from DefaultCommandTree", name)
		}
	}

	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	op, err := srv.RegisterPlayer(server.Profile{Name: "TreeAuditOp", UUID: server.OfflineUUID("TreeAuditOp")}, func(int32, []byte) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(op)
	if err := srv.GrantOp(op.Profile); err != nil {
		t.Fatal(err)
	}

	// Verify root suggestions and /help suggestions match allVanillaCommandNames.
	_, _, rootSugg := ComputeCommandSuggestions(srv, op, "/")
	if len(rootSugg) != len(allVanillaCommandNames) {
		t.Fatalf("ComputeCommandSuggestions('/') returned %d entries, want %d", len(rootSugg), len(allVanillaCommandNames))
	}
	for i, name := range allVanillaCommandNames {
		if rootSugg[i] != name {
			t.Fatalf("rootSugg[%d] = %q, want %q", i, rootSugg[i], name)
		}
	}
	_, _, helpSugg := ComputeCommandSuggestions(srv, op, "/help ")
	if len(helpSugg) != len(allVanillaCommandNames) {
		t.Fatalf("ComputeCommandSuggestions('/help ') returned %d entries, want %d", len(helpSugg), len(allVanillaCommandNames))
	}

	// Verify every command advertised in DefaultCommandTree is dispatched by
	// ExecuteCommandWithContext (never falls through to "Unknown command:").
	for _, name := range allVanillaCommandNames {
		reply := ExecuteCommand(srv, op, "/"+name)
		if strings.HasPrefix(reply, "Unknown command:") {
			t.Errorf("advertised command /%s fell through to unknown command: %q", name, reply)
		}
	}
}



