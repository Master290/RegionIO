package network

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/server"
	"regionio/internal/world"
)

func buildValidKnownPacksPacket() protocol.Packet {
	w := protocol.NewWriter(32)
	w.VarInt(1).
		String(registry.CorePack.Namespace).
		String(registry.CorePack.ID).
		String(registry.CorePack.Version)
	return protocol.Packet{ID: protocol.ConfigKnownPacksServer, Data: w.Bytes()}
}

func TestConfigurationFSMRejectsDuplicateKnownPacksAndPrematureFinish(t *testing.T) {
	srv := newMinimalTestServer(t, 10)
	rec := &recordingConn{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger(), ctx: ctx}
	defer h.conn.Close()
	h.conn.Profile = server.Profile{Name: "FSMTester", UUID: server.OfflineUUID("FSMTester")}
	h.conn.SetState(protocol.StateConfiguration)

	if err := h.beginConfiguration(); err != nil {
		t.Fatalf("beginConfiguration: %v", err)
	}
	if h.configStep != configStepWaitKnownPacks {
		t.Fatalf("configStep = %d, want configStepWaitKnownPacks", h.configStep)
	}
	_ = rec.take(t)

	// 1. Premature Finish before KnownPacks must be rejected.
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound}); err == nil {
		t.Fatal("expected premature ConfigFinishServerbound before KnownPacks to be rejected")
	}

	// 2. KnownPacks with trailing garbage must be rejected without advancing state.
	kp := buildValidKnownPacksPacket()
	badKP := protocol.Packet{ID: kp.ID, Data: append(append([]byte(nil), kp.Data...), 0xFF)}
	if err := h.dispatch(badKP); err == nil {
		t.Fatal("expected KnownPacks with trailing bytes to be rejected")
	}
	if h.configStep != configStepWaitKnownPacks {
		t.Fatalf("configStep after bad KnownPacks = %d, want configStepWaitKnownPacks", h.configStep)
	}

	// 3. Valid KnownPacks advances to configStepWaitFinish and sends FinishConfiguration.
	if err := h.dispatch(kp); err != nil {
		t.Fatalf("valid KnownPacks failed: %v", err)
	}
	if h.configStep != configStepWaitFinish {
		t.Fatalf("configStep after KnownPacks = %d, want configStepWaitFinish", h.configStep)
	}
	_ = rec.take(t)

	// 4. Duplicate KnownPacks must be rejected (no second registry/tag amplification).
	if err := h.dispatch(kp); err == nil {
		t.Fatal("expected duplicate KnownPacks to be rejected")
	}
	if extra := rec.take(t); len(extra) != 0 {
		t.Fatalf("duplicate KnownPacks emitted %d packets, want 0", len(extra))
	}

	// 5. FinishConfiguration with trailing bytes must be rejected.
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound, Data: []byte{0x01}}); err == nil {
		t.Fatal("expected ConfigFinishServerbound with trailing bytes to be rejected")
	}

	// 6. Valid FinishConfiguration enters Play.
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound}); err != nil {
		t.Fatalf("valid ConfigFinishServerbound failed: %v", err)
	}
	defer srv.UnregisterPlayer(h.session)
	if h.conn.State() != protocol.StatePlay || h.configStep != configStepDone {
		t.Fatalf("after Finish: state=%v configStep=%d", h.conn.State(), h.configStep)
	}
	_ = rec.take(t)

	// 7. Reconfiguration (/reload: Play -> Configuration -> Play) resets configStep cleanly.
	if err := h.BeginReconfiguration(); err != nil {
		t.Fatalf("BeginReconfiguration: %v", err)
	}
	if err := h.dispatch(protocol.Packet{ID: protocol.PlayConfigurationAcknowledged}); err != nil {
		t.Fatalf("PlayConfigurationAcknowledged: %v", err)
	}
	if h.conn.State() != protocol.StateConfiguration || h.configStep != configStepWaitKnownPacks {
		t.Fatalf("after reconfig ack: state=%v configStep=%d", h.conn.State(), h.configStep)
	}
	// Premature Finish during reconfig must still be rejected.
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound}); err == nil {
		t.Fatal("expected premature Finish during reconfiguration to be rejected")
	}
	if err := h.dispatch(kp); err != nil {
		t.Fatalf("KnownPacks during reconfiguration: %v", err)
	}
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound}); err != nil {
		t.Fatalf("Finish during reconfiguration: %v", err)
	}
	if h.conn.State() != protocol.StatePlay {
		t.Fatalf("state after reconfiguration finish = %v, want StatePlay", h.conn.State())
	}
}

func TestConfigurationFSMBlocksRequiredResourcePackBypass(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	rp := server.ResourcePackInfo{
		URL:      "https://example.com/required.zip",
		Hash:     "0123456789abcdef0123456789abcdef01234567",
		Required: true,
	}
	cfg.ResourcePack = &rp
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	rec := &recordingConn{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger(), ctx: ctx}
	defer h.conn.Close()
	h.conn.Profile = server.Profile{Name: "PackUser", UUID: server.OfflineUUID("PackUser")}
	h.conn.SetState(protocol.StateConfiguration)
	if err := h.beginConfiguration(); err != nil {
		t.Fatalf("beginConfiguration: %v", err)
	}
	if err := h.dispatch(buildValidKnownPacksPacket()); err != nil {
		t.Fatalf("KnownPacks: %v", err)
	}
	_ = rec.take(t)

	// Attempting Finish without loading required pack must fail + send ConfigDisconnect.
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound}); err == nil {
		t.Fatal("expected Finish without required resource pack response to fail")
	}
	if countPackets(rec.take(t), protocol.ConfigDisconnect) != 1 {
		t.Fatal("expected ConfigDisconnect on required resource pack bypass attempt")
	}

	// Sending only ACCEPTED (not yet SUCCESSFULLY_LOADED) must still block Finish.
	accepted := server.EncodeResourcePackResponsePacket(rp.NormalizedID(), server.ResourcePackActionAccepted)
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigResourcePackResp, Data: accepted}); err != nil {
		t.Fatalf("ResourcePackActionAccepted: %v", err)
	}
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound}); err == nil {
		t.Fatal("expected Finish with only ACCEPTED (not SUCCESSFULLY_LOADED) to fail")
	}
	_ = rec.take(t)

	// Once SUCCESSFULLY_LOADED arrives for matching pack ID, Finish succeeds.
	loaded := server.EncodeResourcePackResponsePacket(rp.NormalizedID(), server.ResourcePackActionSuccessfullyLoaded)
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigResourcePackResp, Data: loaded}); err != nil {
		t.Fatalf("ResourcePackActionSuccessfullyLoaded: %v", err)
	}
	if err := h.dispatch(protocol.Packet{ID: protocol.ConfigFinishServerbound}); err != nil {
		t.Fatalf("Finish after required resource pack loaded failed: %v", err)
	}
	defer srv.UnregisterPlayer(h.session)
	if h.conn.State() != protocol.StatePlay {
		t.Fatalf("state = %v, want StatePlay", h.conn.State())
	}
}

func TestLoginStartTrailingBytesAndUnsolicitedPluginResponse(t *testing.T) {
	srv := newMinimalTestServer(t, 10)

	// Trailing byte after LoginStart UUID must be rejected.
	hBad := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger(), protocolVersion: protocol.ProtocolVersion}
	defer hBad.conn.Close()
	hBad.conn.SetState(protocol.StateLogin)
	ls := protocol.NewWriter(32).String("Alice").UUID(server.OfflineUUID("Alice")).Byte(0x01)
	if err := hBad.dispatch(protocol.Packet{ID: protocol.LoginStartID, Data: ls.Bytes()}); err == nil {
		t.Fatal("expected LoginStart with trailing bytes to be rejected")
	}

	// Unsolicited LoginPluginResponse is dropped cleanly without advancing loginStep;
	// LoginAcknowledged with trailing bytes is rejected.
	h := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger(), protocolVersion: protocol.ProtocolVersion}
	defer h.conn.Close()
	h.conn.SetState(protocol.StateLogin)

	pluginResp := protocol.NewWriter(8).VarInt(99).Bool(false)
	if err := h.dispatch(protocol.Packet{ID: protocol.LoginPluginResponse, Data: pluginResp.Bytes()}); err != nil {
		t.Fatalf("unsolicited LoginPluginResponse returned error: %v", err)
	}
	if h.conn.loginStep != loginStepStart {
		t.Fatalf("loginStep mutated by unsolicited LoginPluginResponse: %d", h.conn.loginStep)
	}

	validLS := protocol.NewWriter(32).String("Alice").UUID(server.OfflineUUID("Alice"))
	if err := h.dispatch(protocol.Packet{ID: protocol.LoginStartID, Data: validLS.Bytes()}); err != nil {
		t.Fatalf("valid LoginStart: %v", err)
	}
	if err := h.dispatch(protocol.Packet{ID: protocol.LoginAcknowledgedID, Data: []byte{0x00}}); err == nil {
		t.Fatal("expected LoginAcknowledged with trailing bytes to be rejected")
	}
}

func TestCookiesCapAndDropUnsolicitedResponses(t *testing.T) {
	srv := newMinimalTestServer(t, 10)
	rec := &recordingConn{}
	h := &handler{
		conn:                  NewConn(rec),
		srv:                   srv,
		log:                   discardLogger(),
		strictCookieResponses: true,
	}
	defer h.conn.Close()

	// 1. Unsolicited CookieResponseLogin must be dropped (not stored in h.cookies).
	h.conn.SetState(protocol.StateLogin)
	if err := h.dispatch(protocol.Packet{
		ID:   protocol.CookieResponseLogin,
		Data: server.EncodeCookieResponsePacket("unsolicited:login", []byte("evil")),
	}); err != nil {
		t.Fatalf("CookieResponseLogin: %v", err)
	}
	if len(h.cookies) != 0 {
		t.Fatalf("unsolicited login cookie was stored: %v", h.cookies)
	}

	// 2. Requested cookie in Configuration is accepted once, and replay is dropped.
	h.conn.SetState(protocol.StateConfiguration)
	if err := h.requestCookie("regionio:session"); err != nil {
		t.Fatalf("requestCookie: %v", err)
	}
	_ = rec.take(t)
	if err := h.dispatch(protocol.Packet{
		ID:   protocol.ConfigCookieResponse,
		Data: server.EncodeCookieResponsePacket("regionio:session", []byte("v1")),
	}); err != nil {
		t.Fatalf("ConfigCookieResponse: %v", err)
	}
	if !bytes.Equal(h.cookies["regionio:session"], []byte("v1")) {
		t.Fatalf("requested cookie = %q, want v1", h.cookies["regionio:session"])
	}
	// Replaying without a new request must be dropped (value stays v1).
	if err := h.dispatch(protocol.Packet{
		ID:   protocol.ConfigCookieResponse,
		Data: server.EncodeCookieResponsePacket("regionio:session", []byte("v2")),
	}); err != nil {
		t.Fatalf("replayed ConfigCookieResponse: %v", err)
	}
	if !bytes.Equal(h.cookies["regionio:session"], []byte("v1")) {
		t.Fatalf("replayed unsolicited cookie overwrote value: %q", h.cookies["regionio:session"])
	}

	// 3. Unsolicited PlayCookieResponseSB dropped when strictCookieResponses=true.
	h.conn.SetState(protocol.StatePlay)
	if err := h.dispatch(protocol.Packet{
		ID:   protocol.PlayCookieResponseSB,
		Data: server.EncodeCookieResponsePacket("unsolicited:play", []byte("bad")),
	}); err != nil {
		t.Fatalf("PlayCookieResponseSB: %v", err)
	}
	if _, ok := h.cookies["unsolicited:play"]; ok {
		t.Fatal("unsolicited play cookie was stored")
	}

	// 4. Per-connection cap (max 32 keys, max 5 KiB payload) enforced unconditionally.
	hCap := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger()}
	defer hCap.conn.Close()

	hCap.storeCookie("oversized:key", bytes.Repeat([]byte{'A'}, maxCookieBytes+1))
	if len(hCap.cookies) != 0 {
		t.Fatalf("oversized cookie (>5 KiB) was stored: %d entries", len(hCap.cookies))
	}

	maxPayload := bytes.Repeat([]byte{'B'}, maxCookieBytes)
	for i := 0; i < maxCookiesPerConn+10; i++ {
		hCap.storeCookie(fmt.Sprintf("regionio:k%d", i), maxPayload)
	}
	if len(hCap.cookies) != maxCookiesPerConn {
		t.Fatalf("len(hCap.cookies) = %d, want cap %d", len(hCap.cookies), maxCookiesPerConn)
	}
}
