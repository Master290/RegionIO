package network

import (
	"fmt"
	"testing"

	"regionio/internal/server"
	"regionio/internal/world"
)

func newSelectorBenchServer(tb testing.TB, numPlayers, numEntities int) (*server.Server, []*server.PlayerSession) {
	tb.Helper()
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.WorldSeed = 1337
	cfg.MaxPlayers = max(32, numPlayers+4)
	srv, err := server.NewWithCache(cfg, world.NewCache(256, world.GenerateFlat))
	if err != nil {
		tb.Fatalf("server.NewWithCache: %v", err)
	}

	players := make([]*server.PlayerSession, 0, numPlayers)
	for i := 0; i < numPlayers; i++ {
		name := fmt.Sprintf("Player%02d", i)
		p, err := srv.RegisterPlayer(server.Profile{
			Name: name,
			UUID: server.OfflineUUID(name),
		}, func(int32, []byte) error { return nil })
		if err != nil {
			tb.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		_ = srv.GrantOp(p.Profile)
		gm := server.GameModeSurvival
		if i%4 == 1 {
			gm = server.GameModeCreative
		}
		_ = srv.SetPlayerGameMode(p, gm)
		// Spread players across a 120x120 area centered near (0, 65, 0)
		px := float64((i%5)*18 - 36)
		pz := float64((i/5)*18 - 18)
		srv.SetPlayerTransform(p, px, 65, pz, float32((i*37)%360-180), 0, true)
		if i%2 == 0 {
			srv.AddPlayerTag(p, "vip")
		}
		players = append(players, p)
	}

	entityTypes := []string{
		"minecraft:zombie",
		"minecraft:skeleton",
		"minecraft:cow",
		"minecraft:pig",
		"minecraft:creeper",
		"minecraft:sheep",
	}
	for i := 0; i < numEntities; i++ {
		// Spread entities across a 320x320 area (~20x20 chunks) so spatial
		// filtering tests realistic chunk density while keeping some nearby.
		ring := i % 20
		angle := i / 20
		ex := float64((ring-10)*16 + (i % 13))
		ez := float64(((angle%20)-10)*16 + ((i * 7) % 13))
		dim := world.DimensionOverworld
		if i%25 == 0 {
			dim = world.DimensionNether
		}
		ent := &world.Entity{
			TypeName:  entityTypes[i%len(entityTypes)],
			Dimension: dim,
			X:         ex,
			Y:         65,
			Z:         ez,
		}
		id := srv.Entities().Add(ent)
		if i%3 == 0 {
			srv.AddEntityTag(id, "active")
		}
		if i%5 == 0 {
			srv.AddEntityTag(id, "boss")
		}
	}

	return srv, players
}

func BenchmarkParseSelectorComplex(b *testing.B) {
	srv, players := newSelectorBenchServer(b, 4, 8)
	ctx := NewCommandContext(srv, players[0])

	b.Run("Repeated", func(b *testing.B) {
		const sel = "@e[type=zombie,type=!skeleton,tag=boss,tag=!dead,distance=1..120,x=0,y=65,z=0,dx=80,dy=10,dz=80,sort=nearest,limit=5]"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, sel)
			if err != nil {
				b.Fatal(err)
			}
			_ = targets
		}
	})

	b.Run("Uncached", func(b *testing.B) {
		selectors := make([]string, 256)
		for i := range selectors {
			selectors[i] = fmt.Sprintf(
				"@e[type=zombie,type=!skeleton,tag=boss,tag=!dead,distance=1..%d,x=%d,y=65,z=%d,dx=80,dy=10,dz=80,sort=nearest,limit=5]",
				100+i, i%17, (i*3)%17,
			)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, selectors[i&255])
			if err != nil {
				b.Fatal(err)
			}
			_ = targets
		}
	})
}

func BenchmarkResolveSelectorEntities500(b *testing.B) {
	srv, players := newSelectorBenchServer(b, 8, 500)
	ctx := NewCommandContext(srv, players[0])
	ctx.X, ctx.Y, ctx.Z = 0, 65, 0

	b.Run("TypeDistanceNearestLimit5", func(b *testing.B) {
		const sel = "@e[type=minecraft:zombie,distance=..24,sort=nearest,limit=5]"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, sel)
			if err != nil {
				b.Fatal(err)
			}
			_ = targets
		}
	})

	b.Run("DistanceOnly16", func(b *testing.B) {
		const sel = "@e[distance=..16]"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, sel)
			if err != nil {
				b.Fatal(err)
			}
			_ = targets
		}
	})

	b.Run("TypeAndTagLimit10", func(b *testing.B) {
		const sel = "@e[type=zombie,tag=active,limit=10]"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, sel)
			if err != nil {
				b.Fatal(err)
			}
			_ = targets
		}
	})

	b.Run("VolumeBoxDXDYDZ", func(b *testing.B) {
		const sel = "@e[x=-16,y=60,z=-16,dx=32,dy=10,dz=32,type=!minecraft:player]"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, sel)
			if err != nil {
				b.Fatal(err)
			}
			_ = targets
		}
	})
}

func BenchmarkResolveSelectorNearestPlayer(b *testing.B) {
	srv, players := newSelectorBenchServer(b, 20, 100)
	ctx := NewCommandContext(srv, players[0])
	ctx.X, ctx.Y, ctx.Z = 10, 65, 10

	b.Run("NearestP", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, "@p")
			if err != nil || len(targets) != 1 {
				b.Fatalf("unexpected @p result: %d, %v", len(targets), err)
			}
		}
	})

	b.Run("NearestPWithFilter", func(b *testing.B) {
		const sel = "@p[gamemode=survival,tag=vip,distance=..80]"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, sel)
			if err != nil {
				b.Fatal(err)
			}
			_ = targets
		}
	})

	b.Run("Self", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, "@s")
			if err != nil || len(targets) != 1 {
				b.Fatalf("unexpected @s result: %d, %v", len(targets), err)
			}
		}
	})

	b.Run("AllPlayers", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			targets, err := ResolveTargets(srv, ctx, "@a")
			if err != nil || len(targets) != 20 {
				b.Fatalf("unexpected @a result: %d, %v", len(targets), err)
			}
		}
	})
}

func BenchmarkExecuteChain(b *testing.B) {
	srv, players := newSelectorBenchServer(b, 8, 200)
	alice := players[0]
	srv.SetPlayerTransform(alice, 0, 65, 0, 0, 0, true)
	srv.Chunks().SetBlock(0, 64, 0, world.StateStone)
	_ = ExecuteCommand(srv, alice, "/scoreboard objectives add pts dummy")
	for _, p := range players {
		_, _ = srv.SetScore(p.Profile.Name, "pts", 50)
	}
	ctx := NewCommandContext(srv, alice)

	b.Run("AsAtPositionedIfRun", func(b *testing.B) {
		args := []string{
			"as", "@a[tag=vip]",
			"at", "@s",
			"positioned", "~1", "~", "~-1",
			"if", "dimension", "minecraft:overworld",
			"if", "score", "@s", "pts", "matches", "10..100",
			"if", "entity", "@e[type=zombie,distance=..32]",
			"run", "return", "1",
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if reply := execExecute(srv, ctx, args); reply == "" {
				b.Fatal("expected non-empty reply")
			}
		}
	})

	b.Run("EntityBranchStoreScore", func(b *testing.B) {
		args := []string{
			"as", "@e[type=zombie,distance=..32,sort=nearest,limit=5]",
			"at", "@s",
			"store", "result", "score", "Player00", "pts",
			"if", "dimension", "overworld",
			"run", "return", "42",
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = execExecute(srv, ctx, args)
		}
	})
}

func TestSelectorOrderingTieBreakAndLimitsParity(t *testing.T) {
	srv, players := newSelectorBenchServer(t, 4, 0)
	// Put players and entities at exact controlled coordinates to verify tie-breaking:
	// Players always precede entities on distance ties; within each group ordered by EntityID asc.
	srv.SetPlayerTransform(players[0], 0, 65, 0, 0, 0, true)   // dist 0
	srv.SetPlayerTransform(players[1], 10, 65, 0, 0, 0, true)  // dist 10
	srv.SetPlayerTransform(players[2], -10, 65, 0, 0, 0, true) // dist 10 (tie with players[1])
	srv.SetPlayerTransform(players[3], 20, 65, 0, 0, 0, true)  // dist 20

	z1 := srv.Entities().Add(&world.Entity{TypeName: "minecraft:zombie", Dimension: world.DimensionOverworld, X: 0, Y: 65, Z: 10})  // dist 10
	z2 := srv.Entities().Add(&world.Entity{TypeName: "minecraft:zombie", Dimension: world.DimensionOverworld, X: 0, Y: 65, Z: -10}) // dist 10
	z3 := srv.Entities().Add(&world.Entity{TypeName: "minecraft:cow", Dimension: world.DimensionOverworld, X: 0, Y: 65, Z: 20})     // dist 20
	zNether := srv.Entities().Add(&world.Entity{TypeName: "minecraft:zombie", Dimension: world.DimensionNether, X: 0, Y: 65, Z: 0}) // other dim

	ctx := NewCommandContext(srv, players[0])
	ctx.X, ctx.Y, ctx.Z = 0, 65, 0

	// Nearest order across players + entities (distance ties broken: players asc, then entities asc)
	got, err := ResolveTargets(srv, ctx, "@e[sort=nearest]")
	if err != nil {
		t.Fatalf("@e[sort=nearest]: %v", err)
	}
	wantIDs := []int32{players[0].EntityID, players[1].EntityID, players[2].EntityID, z1, z2, players[3].EntityID, z3, zNether}
	// Note: without spatial args, @e does NOT require same dimension, so zNether (at 0,65,0 -> dist 0)
	// ties with players[0] (player comes before entity!).
	wantIDs = []int32{players[0].EntityID, zNether, players[1].EntityID, players[2].EntityID, z1, z2, players[3].EntityID, z3}
	if len(got) != len(wantIDs) {
		t.Fatalf("@e[sort=nearest] len = %d, want %d", len(got), len(wantIDs))
	}
	for i, w := range wantIDs {
		if got[i].EntityID() != w {
			t.Fatalf("@e[sort=nearest][%d] = %d, want %d", i, got[i].EntityID(), w)
		}
	}

	// With spatial arg (distance=..30), Nether entity is excluded by requireSameDim.
	got, err = ResolveTargets(srv, ctx, "@e[distance=..30,sort=nearest]")
	if err != nil {
		t.Fatalf("@e[distance=..30,sort=nearest]: %v", err)
	}
	wantSameDim := []int32{players[0].EntityID, players[1].EntityID, players[2].EntityID, z1, z2, players[3].EntityID, z3}
	if len(got) != len(wantSameDim) {
		t.Fatalf("@e[distance=..30,sort=nearest] len = %d, want %d", len(got), len(wantSameDim))
	}
	for i, w := range wantSameDim {
		if got[i].EntityID() != w {
			t.Fatalf("@e[distance=..30,sort=nearest][%d] = %d, want %d", i, got[i].EntityID(), w)
		}
	}

	// Top-K (limit=4) must match prefix of full nearest order identically.
	gotTop4, err := ResolveTargets(srv, ctx, "@e[distance=..30,sort=nearest,limit=4]")
	if err != nil || len(gotTop4) != 4 {
		t.Fatalf("limit=4: len=%d err=%v", len(gotTop4), err)
	}
	for i := 0; i < 4; i++ {
		if gotTop4[i].EntityID() != wantSameDim[i] {
			t.Fatalf("top4[%d] = %d, want %d", i, gotTop4[i].EntityID(), wantSameDim[i])
		}
	}

	// Single-target nearest (limit=1) and furthest (c=-2)
	gotOne, err := ResolveTargets(srv, ctx, "@e[distance=5..30,sort=nearest,limit=1]")
	if err != nil || len(gotOne) != 1 || gotOne[0].EntityID() != players[1].EntityID {
		t.Fatalf("nearest limit=1 = %v, %v (want %d)", gotOne, err, players[1].EntityID)
	}
	gotFurthest, err := ResolveTargets(srv, ctx, "@e[distance=..30,c=-2]")
	if err != nil || len(gotFurthest) != 2 {
		t.Fatalf("c=-2: len=%d err=%v", len(gotFurthest), err)
	}
	if gotFurthest[0].EntityID() != players[3].EntityID || gotFurthest[1].EntityID() != z3 {
		t.Fatalf("c=-2 = [%d, %d], want [%d, %d]", gotFurthest[0].EntityID(), gotFurthest[1].EntityID(), players[3].EntityID, z3)
	}

	// Arbitrary order with limit=1 (must pick lowest player EntityID) and type=!player limit=1 (lowest entity ID)
	gotArb1, err := ResolveTargets(srv, ctx, "@e[limit=1]")
	if err != nil || len(gotArb1) != 1 || gotArb1[0].EntityID() != players[0].EntityID {
		t.Fatalf("@e[limit=1] = %v, %v", gotArb1, err)
	}
	gotArbMob1, err := ResolveTargets(srv, ctx, "@e[type=!player,limit=1]")
	if err != nil || len(gotArbMob1) != 1 || gotArbMob1[0].EntityID() != z1 {
		t.Fatalf("@e[type=!player,limit=1] = %v, %v (want %d)", gotArbMob1, err, z1)
	}

	// @r with non-player type includes mobs in same dimension
	gotRandMob, err := ResolveTargets(srv, ctx, "@r[type=zombie]")
	if err != nil || len(gotRandMob) != 1 {
		t.Fatalf("@r[type=zombie] = %v, %v", gotRandMob, err)
	}
	if gotRandMob[0].EntityID() != z1 && gotRandMob[0].EntityID() != z2 {
		t.Fatalf("@r[type=zombie] picked %d (want %d or %d)", gotRandMob[0].EntityID(), z1, z2)
	}
}

func TestSelectorChunkBoundarySpatialAndFilterParity(t *testing.T) {
	srv, players := newSelectorBenchServer(t, 2, 0)
	alice, bob := players[0], players[1]
	srv.SetPlayerTransform(alice, 0, 65, 0, 0, 0, true)
	srv.SetPlayerTransform(bob, 16, 65, 16, 0, 0, true)
	_ = srv.SetPlayerExperience(alice, 12, 200, 0.5)
	_ = srv.SetPlayerExperience(bob, 3, 20, 0.0)
	_ = srv.SetPlayerGameMode(alice, server.GameModeSurvival)
	_ = srv.SetPlayerGameMode(bob, server.GameModeCreative)
	srv.AddPlayerTag(alice, "alpha")
	srv.AddPlayerTag(alice, "beta")
	srv.AddPlayerTag(bob, "alpha")

	// Entities placed right on positive & negative chunk boundaries
	boundaryCoords := [][3]float64{
		{-16.0, 65, -16.0},
		{-0.001, 65, 0.0},
		{0.0, 65, 0.0},
		{15.999, 65, 0.0},
		{16.0, 65, 0.0},
		{32.0, 65, 0.0},
	}
	var ids []int32
	for _, c := range boundaryCoords {
		id := srv.Entities().Add(&world.Entity{
			TypeName:  "minecraft:zombie",
			Dimension: world.DimensionOverworld,
			X:         c[0],
			Y:         c[1],
			Z:         c[2],
		})
		ids = append(ids, id)
	}

	ctx := NewCommandContext(srv, alice)
	ctx.X, ctx.Y, ctx.Z = 0, 65, 0

	// Exact distance=..16 must include (-0.001,0), (0,0), (15.999,0), (16.0,0) and exclude (-16,-16) (dist ~22.6) and (32,0)
	got, err := ResolveTargets(srv, ctx, "@e[type=zombie,distance=..16]")
	if err != nil {
		t.Fatalf("boundary distance=..16: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("boundary distance=..16 got %d entities, want 4", len(got))
	}

	// Negative dx/dy/dz volume box
	gotBox, err := ResolveTargets(srv, ctx, "@e[type=zombie,x=0,y=70,z=0,dx=-16,dy=-10,dz=-16]")
	if err != nil {
		t.Fatalf("negative dx/dy/dz: %v", err)
	}
	// Includes (-16,-16), (-0.001,0), (0,0) -> 3 zombies
	if len(gotBox) != 3 {
		t.Fatalf("negative dx/dy/dz got %d, want 3", len(gotBox))
	}

	// Disjoint distance + box intersection -> empty result without error
	gotEmpty, err := ResolveTargets(srv, ctx, "@e[x=100,y=65,z=100,dx=5,dy=5,dz=5,distance=..10]")
	if err != nil || len(gotEmpty) != 0 {
		t.Fatalf("disjoint distance+box = %d, %v (want 0, nil)", len(gotEmpty), err)
	}

	// Level and gamemode exclude non-player entities even on @e
	gotLvl, err := ResolveTargets(srv, ctx, "@e[level=10..20]")
	if err != nil || len(gotLvl) != 1 || gotLvl[0].Player != alice {
		t.Fatalf("@e[level=10..20] = %v, %v", gotLvl, err)
	}
	gotGM, err := ResolveTargets(srv, ctx, "@e[gamemode=creative]")
	if err != nil || len(gotGM) != 1 || gotGM[0].Player != bob {
		t.Fatalf("@e[gamemode=creative] = %v, %v", gotGM, err)
	}

	// Multi-tag AND / NOR + @s with filters
	gotSelfMatch, err := ResolveTargets(srv, ctx, "@s[tag=alpha,tag=beta,tag=!gamma,gamemode=!creative]")
	if err != nil || len(gotSelfMatch) != 1 || gotSelfMatch[0].Player != alice {
		t.Fatalf("@s filter match = %v, %v", gotSelfMatch, err)
	}
	gotSelfNoMatch, err := ResolveTargets(srv, ctx, "@s[tag=alpha,tag=!beta]")
	if err != nil || len(gotSelfNoMatch) != 0 {
		t.Fatalf("@s filter non-match = %v, %v", gotSelfNoMatch, err)
	}

	// UUID lookup (uppercase & lowercase) and non-existent player lookup
	ent0 := srv.Entities().Get(ids[0])
	uuidStr := server.FormatUUID(ent0.UUID)
	gotUUID, err := ResolveTargets(srv, ctx, uuidStr)
	if err != nil || len(gotUUID) != 1 || gotUUID[0].EntityID() != ids[0] {
		t.Fatalf("UUID lookup(%s) = %v, %v", uuidStr, gotUUID, err)
	}
	if _, err := ResolveTargets(srv, ctx, "NoSuchPlayer"); err == nil || err.Error() != `Player "NoSuchPlayer" not found` {
		t.Fatalf("missing player err = %v", err)
	}

	// Exact error messages for invalid selectors
	badCases := []struct {
		sel     string
		wantErr string
	}{
		{"", "empty target selector"},
		{"@e[type=zombie", `invalid selector syntax "@e[type=zombie"`},
		{"@x", `unknown selector "@x"`},
		{"@e[broken]", `invalid selector argument "broken"`},
		{"@e[distance=-1..5]", "distance cannot be negative"},
		{"@e[limit=0]", "invalid limit=0"},
		{"@e[sort=weird]", `unknown sort order "weird"`},
		{"@e[foo=bar]", `unknown selector option "foo"`},
	}
	for _, tc := range badCases {
		if _, err := ResolveTargets(srv, ctx, tc.sel); err == nil || err.Error() != tc.wantErr {
			t.Errorf("ResolveTargets(%q) err = %v, want %q", tc.sel, err, tc.wantErr)
		}
	}
}

func TestExecuteAndReplyEvalParity(t *testing.T) {
	srv, players := newSelectorBenchServer(t, 2, 20)
	alice, bob := players[0], players[1]
	srv.SetPlayerTransform(alice, 0, 65, 0, 0, 0, true)
	srv.SetPlayerTransform(bob, 5, 65, 5, 90, 10, true)
	_ = ExecuteCommand(srv, alice, "/scoreboard objectives add pts dummy")
	_, _ = srv.SetScore("Player00", "pts", 25)
	_, _ = srv.SetScore("Player01", "pts", 10)

	// Terminal vs non-terminal if entity
	if out := ExecuteCommand(srv, alice, "/execute if entity @a"); out != "Test passed, count: 2" {
		t.Fatalf("terminal if entity @a = %q", out)
	}
	if out := ExecuteCommand(srv, alice, "/execute if entity @a[limit=1]"); out != "Test passed, count: 1" {
		t.Fatalf("terminal if entity @a[limit=1] = %q", out)
	}
	if out := ExecuteCommand(srv, alice, "/execute if entity @a run return 7"); out != "Returned 7" {
		t.Fatalf("non-terminal if entity run return = %q", out)
	}
	if out := ExecuteCommand(srv, alice, "/execute unless entity @a[tag=nonexistent] run return 1"); out != "Returned 1" {
		t.Fatalf("unless entity run return = %q", out)
	}

	// Direct run fast-path respects admin permission checks
	_ = srv.RevokeOp(bob.Profile.Name)
	ctxBob := NewCommandContext(srv, bob)
	if out := execExecute(srv, ctxBob, []string{"run", "return", "1"}); out != "You do not have permission to use this command" {
		t.Fatalf("non-op run return = %q", out)
	}

	// Positioned as @s, rotated as @s, store result score @s / fake holder
	if out := ExecuteCommand(srv, alice, "/execute as @a[limit=1] at @s positioned as @s rotated as @s store result score #fake pts run return 99"); out != "Returned 99" {
		t.Fatalf("execute chain = %q", out)
	}
	if sc, ok := srv.GetScore("#fake", "pts"); !ok || sc != 99 {
		t.Fatalf("#fake pts = (%d, %v), want (99, true)", sc, ok)
	}

	// evaluateReplySuccessAndResult parity
	replyCases := []struct {
		reply   string
		wantSuc int32
		wantRes int32
	}{
		{"", 0, 0},
		{"Usage: /foo", 0, 0},
		{"UNKNOWN command", 0, 0},
		{"Test failed", 0, 0},
		{"You do not have permission to use this command", 0, 0},
		{"Returned 42", 1, 42},
		{"Returned -5", 1, -5},
		{"Test passed, count: 13", 1, 13},
		{"Entity has data 6.75f", 1, 6},
		{"Teleported Alice to (10, 64, -3)", 1, -3},
		{"Saved the game", 1, 1},
	}
	for _, tc := range replyCases {
		suc, res := evaluateReplySuccessAndResult(tc.reply)
		if suc != tc.wantSuc || res != tc.wantRes {
			t.Errorf("evaluateReplySuccessAndResult(%q) = (%d,%d), want (%d,%d)", tc.reply, suc, res, tc.wantSuc, tc.wantRes)
		}
	}
}

func TestSelectorAndExecuteConcurrentRace(t *testing.T) {
	srv, players := newSelectorBenchServer(t, 6, 120)
	alice := players[0]
	_ = ExecuteCommand(srv, alice, "/scoreboard objectives add pts dummy")
	for _, p := range players {
		_, _ = srv.SetScore(p.Profile.Name, "pts", 20)
	}

	done := make(chan struct{})
	const workers = 6
	errCh := make(chan error, workers)

	// Writer goroutine mutating entities, player transforms, tags, and scores concurrently.
	go func() {
		defer close(done)
		for i := 0; i < 150; i++ {
			id := srv.Entities().Add(&world.Entity{
				TypeName:  "minecraft:zombie",
				Dimension: world.DimensionOverworld,
				X:         float64((i % 20) - 10),
				Y:         65,
				Z:         float64(((i * 3) % 20) - 10),
			})
			srv.AddEntityTag(id, "active")
			srv.SetPlayerTransform(players[i%len(players)], float64(i%15), 65, float64((i*2)%15), 0, 0, true)
			_, _ = srv.SetScore(players[i%len(players)].Profile.Name, "pts", int32(i%50))
			if i%3 == 0 {
				srv.Entities().Remove(id)
			}
		}
	}()

	selectors := []string{
		"@s",
		"@p",
		"@r",
		"@a[tag=vip]",
		"@e[type=zombie,distance=..24,sort=nearest,limit=5]",
		"@e[type=zombie,tag=active,limit=8]",
		"@e[x=-16,y=60,z=-16,dx=32,dy=10,dz=32,type=!player]",
	}

	for w := 0; w < workers; w++ {
		go func(id int) {
			ctx := NewCommandContext(srv, players[id%len(players)])
			for i := 0; i < 120; i++ {
				sel := selectors[(i+id)%len(selectors)]
				if _, err := ResolveTargets(srv, ctx, sel); err != nil {
					errCh <- err
					return
				}
				// Dynamic uncached selector to exercise concurrent cache stores/loads
				dyn := fmt.Sprintf("@e[type=zombie,distance=..%d,limit=%d,sort=nearest]", 10+(i+id*7)%40, 1+(i%6))
				if _, err := ResolveTargets(srv, ctx, dyn); err != nil {
					errCh <- err
					return
				}
				_ = execExecute(srv, ctx, []string{
					"as", "@a[tag=vip]",
					"at", "@s",
					"if", "entity", "@e[type=zombie,distance=..24]",
					"store", "result", "score", "@s", "pts",
					"run", "return", "1",
				})
			}
			errCh <- nil
		}(w)
	}

	for w := 0; w < workers; w++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent worker error: %v", err)
		}
	}
	<-done
}
