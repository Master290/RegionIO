package network

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestAntiCheatOpsFlyingKickOverNetwork(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.AllowFlight = false
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := server.NewWithCache(cfg, cache)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	rec := &recordingConn{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &handler{
		conn: NewConn(rec),
		srv:  srv,
		log:  slog.Default(),
		ctx:  ctx,
	}
	h.conn.Profile = server.Profile{Name: "SkyCheater", UUID: server.OfflineUUID("SkyCheater")}
	if err := h.beginPlay(); err != nil {
		t.Fatalf("beginPlay: %v", err)
	}
	defer srv.UnregisterPlayer(h.session)
	_ = srv.SetPlayerGameMode(h.session, server.GameModeSurvival)
	hoverY := float64(world.FlatSurfaceY + 15)
	srv.SetPlayerTransform(h.session, 8.5, hoverY, 8.5, 0, 0, false)
	_ = rec.take(t)

	sendMove := func(x, y, z float64, onGround bool) error {
		flag := byte(0)
		if onGround {
			flag = 1
		}
		w := protocol.NewWriter(32).Float64(x).Float64(y).Float64(z).Byte(flag)
		return h.handlePlay(protocol.Packet{ID: protocol.PlayMovePos, Data: w.Bytes()})
	}

	// 1. Teleport ack resets hover count: 50 ticks + PlayAcceptTeleport + 50 ticks must NOT kick.
	for i := 0; i < 50; i++ {
		if err := sendMove(8.5, hoverY, 8.5, false); err != nil {
			t.Fatalf("pre-ack hover tick %d failed: %v", i+1, err)
		}
	}
	tpID := h.session.NextTeleportID()
	ackW := protocol.NewWriter(8).VarInt(tpID)
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayAcceptTeleport, Data: ackW.Bytes()}); err != nil {
		t.Fatalf("PlayAcceptTeleport: %v", err)
	}
	for i := 0; i < 50; i++ {
		if err := sendMove(8.5, hoverY, 8.5, false); err != nil {
			t.Fatalf("post-ack hover tick %d failed: %v", i+1, err)
		}
	}
	// Land to reset cleanly.
	if err := sendMove(8.5, hoverY, 8.5, true); err != nil {
		t.Fatalf("landing move: %v", err)
	}
	_ = rec.take(t)

	// 2. 79 consecutive hovering moves pass; 80th kicks with PlayDisconnect("multiplayer.disconnect.flying").
	for i := 1; i < server.MaxFloatingTicks; i++ {
		if err := sendMove(8.5, hoverY, 8.5, false); err != nil {
			t.Fatalf("hover tick %d unexpectedly kicked: %v", i, err)
		}
	}
	kickErr := sendMove(8.5, hoverY, 8.5, false)
	if !errors.Is(kickErr, ErrFlyingNotEnabled) {
		t.Fatalf("tick %d error = %v, want ErrFlyingNotEnabled", server.MaxFloatingTicks, kickErr)
	}
	pkts := rec.take(t)
	if countPackets(pkts, protocol.PlayDisconnect) != 1 {
		t.Fatalf("expected 1 PlayDisconnect packet, got %+v", pkts)
	}
	var foundKey bool
	for _, p := range pkts {
		if p.ID == protocol.PlayDisconnect && strings.Contains(string(p.Data), "multiplayer.disconnect.flying") {
			foundKey = true
		}
	}
	if !foundKey {
		t.Fatalf("expected PlayDisconnect payload to contain multiplayer.disconnect.flying, got %+v", pkts)
	}

	// 3. When allow-flight=true, 100 hovering moves do NOT kick.
	srv.SetAllowFlight(true)
	for i := 0; i < 100; i++ {
		if err := sendMove(8.5, hoverY, 8.5, false); err != nil {
			t.Fatalf("allow-flight=true tick %d failed: %v", i+1, err)
		}
	}
}

func TestDebugAndMSPTCommandsAndBrigadierTree(t *testing.T) {
	// 1. Brigadier tree includes /debug (start|stop) and /mspt for admins, excludes both for non-ops.
	nodes, rootIdx := DefaultCommandTree()
	root := nodes[rootIdx]
	var debugNode, msptNode *CommandNode
	for _, cid := range root.Children {
		n := &nodes[cid]
		switch n.Name {
		case "debug":
			debugNode = n
		case "mspt":
			msptNode = n
		}
	}
	if debugNode == nil || msptNode == nil {
		t.Fatalf("DefaultCommandTree missing nodes: debug=%v mspt=%v", debugNode != nil, msptNode != nil)
	}
	if msptNode.Flags&CommandFlagExecutable == 0 {
		t.Fatal("/mspt node must be executable")
	}
	var hasStart, hasStop bool
	for _, cid := range debugNode.Children {
		switch nodes[cid].Name {
		case "start":
			hasStart = true
		case "stop":
			hasStop = true
		}
	}
	if !hasStart || !hasStop {
		t.Fatalf("/debug children missing start/stop: start=%v stop=%v", hasStart, hasStop)
	}

	nonOpNodes, nonOpRoot := CommandTreeForPermission(false)
	for _, cid := range nonOpNodes[nonOpRoot].Children {
		name := nonOpNodes[cid].Name
		if name == "debug" || name == "mspt" {
			t.Fatalf("non-op command tree unexpectedly exposed /%s", name)
		}
	}

	// 2. Permission levels: /mspt requires op level 2; /debug requires op level 3.
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	srv.SetOps([]server.OpEntry{
		{Name: "Op1", UUID: server.FormatUUID(server.OfflineUUID("Op1")), Level: 1},
		{Name: "Op2", UUID: server.FormatUUID(server.OfflineUUID("Op2")), Level: 2},
		{Name: "Op3", UUID: server.FormatUUID(server.OfflineUUID("Op3")), Level: 3},
	})
	op1, _ := srv.RegisterPlayer(server.Profile{Name: "Op1", UUID: server.OfflineUUID("Op1")}, nil)
	op2, _ := srv.RegisterPlayer(server.Profile{Name: "Op2", UUID: server.OfflineUUID("Op2")}, nil)
	op3, _ := srv.RegisterPlayer(server.Profile{Name: "Op3", UUID: server.OfflineUUID("Op3")}, nil)

	if got := ExecuteCommand(srv, op1, "/mspt"); !strings.Contains(got, "permission") {
		t.Fatalf("Op1 /mspt = %q, want permission denied", got)
	}
	if got := ExecuteCommand(srv, op1, "/debug start"); !strings.Contains(got, "permission") {
		t.Fatalf("Op1 /debug start = %q, want permission denied", got)
	}
	if got := ExecuteCommand(srv, op2, "/debug start"); !strings.Contains(got, "permission") {
		t.Fatalf("Op2 /debug start = %q, want permission denied", got)
	}

	// Seed MSPT samples and check /mspt output for Op2.
	srv.RecordTickDuration(10 * time.Millisecond)
	srv.RecordTickDuration(20 * time.Millisecond)
	msptOut := ExecuteCommand(srv, op2, "/mspt")
	for _, want := range []string{"TPS:", "MSPT (2t):", "min=10.00ms", "mean=15.00ms", "max=20.00ms", "Players: 3", "Entities:", "Chunks:"} {
		if !strings.Contains(msptOut, want) {
			t.Fatalf("/mspt output %q missing %q", msptOut, want)
		}
	}

	// Check /debug start|stop lifecycle for Op3.
	if got := ExecuteCommand(srv, op3, "/debug stop"); !strings.Contains(got, "No debug profiling") {
		t.Fatalf("/debug stop before start = %q", got)
	}
	if got := ExecuteCommand(srv, op3, "/debug start"); !strings.Contains(got, "Started debug profiling") {
		t.Fatalf("/debug start = %q", got)
	}
	if got := ExecuteCommand(srv, op3, "/debug start"); !strings.Contains(got, "already running") {
		t.Fatalf("duplicate /debug start = %q", got)
	}
	srv.RecordProfilerSubsystem(server.TickSubsystemPlayers, 2*time.Millisecond)
	srv.RecordProfilerSubsystem(server.TickSubsystemEntitiesAI, 5*time.Millisecond)
	stopOut := ExecuteCommand(srv, op3, "/debug stop")
	for _, want := range []string{
		"Stopped debug profiling",
		"players=", "entities_ai=", "block_updates=", "random_ticks=",
		"containers_workstations=", "world_events=", "datapacks=",
	} {
		if !strings.Contains(stopOut, want) {
			t.Fatalf("/debug stop output %q missing %q", stopOut, want)
		}
	}
}

func TestRCONAndQueryIntegrationWithDebugAndMSPT(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.EnableRCON = true
	cfg.RCONPassword = "ops-secret-password"
	cfg.EnableQuery = true
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start RCON on ephemeral port.
	rconSrv, err := NewRCONServer(srv, cfg.RCONPassword, slog.Default())
	if err != nil {
		t.Fatalf("NewRCONServer: %v", err)
	}
	rconLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen RCON: %v", err)
	}
	rconDone := make(chan error, 1)
	go func() { rconDone <- rconSrv.ServeListener(ctx, rconLn) }()

	// Start Query UDP on ephemeral port.
	querySrv := NewQueryServer(srv, slog.Default())
	queryPC, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen Query UDP: %v", err)
	}
	queryDone := make(chan error, 1)
	go func() { queryDone <- querySrv.ServePacketConn(ctx, queryPC) }()

	// 1. Connect via RCON, authenticate, execute /mspt and /debug start|stop.
	client, err := DialRCON(rconLn.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatalf("DialRCON: %v", err)
	}
	defer client.Close()
	if err := client.Authenticate(cfg.RCONPassword); err != nil {
		t.Fatalf("RCON Authenticate: %v", err)
	}
	msptReply, err := client.Execute("mspt")
	if err != nil || !strings.Contains(msptReply, "TPS:") {
		t.Fatalf("RCON mspt = (%q, %v)", msptReply, err)
	}
	startReply, err := client.Execute("debug start")
	if err != nil || !strings.Contains(startReply, "Started debug profiling") {
		t.Fatalf("RCON debug start = (%q, %v)", startReply, err)
	}
	stopReply, err := client.Execute("debug stop")
	if err != nil || !strings.Contains(stopReply, "Stopped debug profiling") {
		t.Fatalf("RCON debug stop = (%q, %v)", stopReply, err)
	}

	// 2. Query UDP handshake + full stat.
	udpConn, err := net.DialTimeout("udp", queryPC.LocalAddr().String(), 3*time.Second)
	if err != nil {
		t.Fatalf("Dial UDP query: %v", err)
	}
	defer udpConn.Close()
	_ = udpConn.SetDeadline(time.Now().Add(3 * time.Second))
	const sid uint32 = 0x01020304
	if _, err := udpConn.Write(EncodeQueryHandshakeRequest(sid)); err != nil {
		t.Fatalf("write query handshake: %v", err)
	}
	buf := make([]byte, 1500)
	n, err := udpConn.Read(buf)
	if err != nil {
		t.Fatalf("read query handshake: %v", err)
	}
	_, token, err := DecodeQueryHandshakeResponse(buf[:n])
	if err != nil {
		t.Fatalf("DecodeQueryHandshakeResponse: %v", err)
	}
	if _, err := udpConn.Write(EncodeQueryStatRequest(sid, token, true)); err != nil {
		t.Fatalf("write full stat: %v", err)
	}
	n, err = udpConn.Read(buf)
	if err != nil {
		t.Fatalf("read full stat: %v", err)
	}
	full, err := DecodeFullStatResponse(buf[:n])
	if err != nil {
		t.Fatalf("DecodeFullStatResponse: %v", err)
	}
	if full.Values["version"] != protocol.GameVersion {
		t.Fatalf("query version = %q, want %q", full.Values["version"], protocol.GameVersion)
	}

	// 3. Cancel context and verify both listeners exit cleanly.
	cancel()
	select {
	case err := <-rconDone:
		if err != nil {
			t.Fatalf("RCON shutdown error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RCON did not shut down cleanly on ctx cancel")
	}
	select {
	case err := <-queryDone:
		if err != nil {
			t.Fatalf("Query shutdown error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Query did not shut down cleanly on ctx cancel")
	}
}
