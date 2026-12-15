package network

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestFormatHasJoinedIP(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"203.0.113.42", "203.0.113.42"},
		{" 2001:db8::1 ", "2001:db8::1"},
		{"::ffff:203.0.113.42", "203.0.113.42"},
		{"fe80::1%eth0", "fe80::1"},
		{"127.0.0.1", ""},
		{"::1", ""},
		{"0.0.0.0", ""},
		{"::", ""},
		{"not-an-ip", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := formatHasJoinedIP(tc.in); got != tc.want {
			t.Errorf("formatHasJoinedIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPreventProxyConnectionsPassesClientIPToHasJoined(t *testing.T) {
	var lastIP string
	var sawIPParam bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		_, sawIPParam = q["ip"]
		lastIP = q.Get("ip")
		_ = json.NewEncoder(w).Encode(hasJoinedResponse{
			ID:   "0123456789abcdef0123456789abcdef",
			Name: q.Get("username"),
		})
	}))
	defer ts.Close()

	origURL := sessionServerURL
	origClient := sessionHTTPClient
	sessionServerURL = ts.URL
	sessionHTTPClient = ts.Client()
	defer func() {
		sessionServerURL = origURL
		sessionHTTPClient = origClient
	}()

	runOnlineLogin := func(t *testing.T, preventProxy bool, remoteIP net.IP) {
		t.Helper()
		cfg := server.DefaultConfig()
		cfg.WorldDir = ""
		cfg.OnlineMode = true
		cfg.PreventProxyConnections = preventProxy
		cfg.CompressionThreshold = -1
		srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()

		cServer, cClient := net.Pipe()
		defer cClient.Close()
		wrapped := stubAddrConn{
			Conn: cServer,
			addr: &net.TCPAddr{IP: remoteIP, Port: 44321},
		}
		conn := NewConn(wrapped)
		defer conn.Close()
		conn.SetState(protocol.StateLogin)

		h := &handler{
			conn:            conn,
			srv:             srv,
			log:             discardLogger(),
			ctx:             context.Background(),
			protocolVersion: protocol.ProtocolVersion,
		}

		// Drain outbound server packets concurrently so net.Pipe writes never block.
		drainDone := make(chan struct{})
		go func() {
			defer close(drainDone)
			buf := make([]byte, 4096)
			for {
				if _, err := cClient.Read(buf); err != nil {
					return
				}
			}
		}()

		ls := protocol.NewWriter(32).String("ProxyTest").UUID(server.OfflineUUID("ProxyTest"))
		if err := h.handleLoginStart(protocol.Packet{ID: protocol.LoginStartID, Data: ls.Bytes()}); err != nil {
			t.Fatalf("handleLoginStart: %v", err)
		}

		privKey, _, err := serverKeyPair()
		if err != nil {
			t.Fatalf("serverKeyPair: %v", err)
		}
		secret := []byte("0123456789abcdef")
		encSecret, err := rsa.EncryptPKCS1v15(rand.Reader, &privKey.PublicKey, secret)
		if err != nil {
			t.Fatalf("encrypt secret: %v", err)
		}
		encToken, err := rsa.EncryptPKCS1v15(rand.Reader, &privKey.PublicKey, h.conn.verifyToken)
		if err != nil {
			t.Fatalf("encrypt token: %v", err)
		}

		er := protocol.NewWriter(256)
		er.VarInt(int32(len(encSecret))).Raw(encSecret)
		er.VarInt(int32(len(encToken))).Raw(encToken)
		if err := h.handleEncryptionResponse(protocol.Packet{ID: protocol.EncryptionResponse, Data: er.Bytes()}); err != nil {
			t.Fatalf("handleEncryptionResponse: %v", err)
		}
		_ = cClient.Close()
		<-drainDone
	}

	// 1. PreventProxyConnections=true with public IP -> ip query param sent.
	runOnlineLogin(t, true, net.ParseIP("203.0.113.55"))
	if !sawIPParam || lastIP != "203.0.113.55" {
		t.Fatalf("PreventProxyConnections=true public IP: sawIP=%v ip=%q, want 203.0.113.55", sawIPParam, lastIP)
	}

	// 2. PreventProxyConnections=true with loopback IP -> ip query param omitted.
	runOnlineLogin(t, true, net.ParseIP("127.0.0.1"))
	if sawIPParam {
		t.Fatalf("PreventProxyConnections=true loopback IP: unexpectedly sent ip=%q", lastIP)
	}

	// 3. PreventProxyConnections=false with public IP -> ip query param omitted.
	runOnlineLogin(t, false, net.ParseIP("203.0.113.55"))
	if sawIPParam {
		t.Fatalf("PreventProxyConnections=false: unexpectedly sent ip=%q", lastIP)
	}
}

func TestDefaultMojangProfileKeysLoadedAndRejectInvalidSignature(t *testing.T) {
	playerPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&playerPriv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cs := server.RemoteChatSession{
		SessionID:           server.OfflineUUID("Session1"),
		ExpiresAtEpochMilli: time.Now().Add(time.Hour).UnixMilli(),
		PublicKeyBytes:      pubDER,
		KeySignature:        make([]byte, 512),
	}
	_, err = server.VerifyProfilePublicKey(server.OfflineUUID("Alice"), cs, time.Now())
	if !errors.Is(err, server.ErrInvalidProfilePublicKeySignature) {
		t.Fatalf("VerifyProfilePublicKey with forged sig = %v, want ErrInvalidProfilePublicKeySignature", err)
	}
}

func assertPlayDisconnectKey(t *testing.T, rec *recordingConn, wantKey string) {
	t.Helper()
	pkts := rec.take(t)
	for _, p := range pkts {
		if p.ID == protocol.PlayDisconnect {
			comp, err := server.DecodeDisconnectPacket(p.Body())
			if err != nil {
				t.Fatalf("DecodeDisconnectPacket: %v", err)
			}
			if comp.Translate != wantKey {
				t.Fatalf("disconnect key = %q, want %q", comp.Translate, wantKey)
			}
			return
		}
	}
	t.Fatalf("expected PlayDisconnect(%q), got packets: %+v", wantKey, pkts)
}

func TestEnforceSecureChatCryptoVerificationEndToEnd(t *testing.T) {
	rootPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	restore := server.SetMojangProfilePublicKeysForTest([]*rsa.PublicKey{&rootPriv.PublicKey})
	defer restore()

	playerPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	playerPubDER, err := x509.MarshalPKIXPublicKey(&playerPriv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.OnlineMode = true
	cfg.EnforceSecureChat = true
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	newOnlineHandler := func(name string) (*handler, *recordingConn) {
		rec := &recordingConn{}
		h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger()}
		h.conn.SetState(protocol.StatePlay)
		h.conn.Profile = server.Profile{Name: name, UUID: server.OfflineUUID(name)}
		sess, err := srv.RegisterPlayer(h.conn.Profile, h.conn.Send)
		if err != nil {
			t.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		h.session = sess
		t.Cleanup(func() {
			srv.UnregisterPlayer(sess)
			_ = h.conn.Close()
		})
		return h, rec
	}

	// 1. Chat before ChatSessionUpdate -> missing_public_key disconnect.
	hNoSess, recNoSess := newOnlineHandler("NoSess")
	var dummySig [256]byte
	dummySig[0] = 0x55
	msgNoSess := server.EncodeServerboundChatPacket(server.ServerboundChatMessage{
		Message:             "no session",
		TimestampEpochMilli: time.Now().UnixMilli(),
		Salt:                1,
		Signature:           &dummySig,
	})
	if err := hNoSess.handlePlay(protocol.Packet{ID: protocol.PlayChatMessage, Data: msgNoSess}); !errors.Is(err, server.ErrMissingChatSession) {
		t.Fatalf("chat without session err = %v, want ErrMissingChatSession", err)
	}
	assertPlayDisconnectKey(t, recNoSess, "multiplayer.disconnect.missing_public_key")

	// 2. Expired ProfilePublicKey -> expired_public_key disconnect.
	hExp, recExp := newOnlineHandler("ExpiredKey")
	expTime := time.Now().Add(-time.Minute).UnixMilli()
	expSig, err := server.SignProfilePublicKey(rootPriv, hExp.conn.Profile.UUID, expTime, playerPubDER)
	if err != nil {
		t.Fatal(err)
	}
	expCS := server.RemoteChatSession{
		SessionID:           server.OfflineUUID("ExpSess"),
		ExpiresAtEpochMilli: expTime,
		PublicKeyBytes:      playerPubDER,
		KeySignature:        expSig,
	}
	if err := hExp.handlePlay(protocol.Packet{ID: protocol.PlayChatSessionUpdateSB, Data: server.EncodeChatSessionUpdatePacket(expCS)}); !errors.Is(err, server.ErrProfilePublicKeyExpired) {
		t.Fatalf("expired key err = %v, want ErrProfilePublicKeyExpired", err)
	}
	assertPlayDisconnectKey(t, recExp, "multiplayer.disconnect.expired_public_key")

	// 3. Tampered KeySignature -> invalid_public_key_signature disconnect.
	hBadKey, recBadKey := newOnlineHandler("BadKey")
	validExp := time.Now().Add(time.Hour).UnixMilli()
	badSig, err := server.SignProfilePublicKey(rootPriv, hBadKey.conn.Profile.UUID, validExp, playerPubDER)
	if err != nil {
		t.Fatal(err)
	}
	badSig[0] ^= 0xff
	badCS := server.RemoteChatSession{
		SessionID:           server.OfflineUUID("BadSess"),
		ExpiresAtEpochMilli: validExp,
		PublicKeyBytes:      playerPubDER,
		KeySignature:        badSig,
	}
	if err := hBadKey.handlePlay(protocol.Packet{ID: protocol.PlayChatSessionUpdateSB, Data: server.EncodeChatSessionUpdatePacket(badCS)}); !errors.Is(err, server.ErrInvalidProfilePublicKeySignature) {
		t.Fatalf("tampered key sig err = %v, want ErrInvalidProfilePublicKeySignature", err)
	}
	assertPlayDisconnectKey(t, recBadKey, "multiplayer.disconnect.invalid_public_key_signature")

	// 4. Valid ChatSessionUpdate + chained RSA-SHA256 chat messages (with LastSeen) + signed commands.
	h, rec := newOnlineHandler("SecureAlice")
	sessionID := server.OfflineUUID("AliceChatSession")
	keySig, err := server.SignProfilePublicKey(rootPriv, h.conn.Profile.UUID, validExp, playerPubDER)
	if err != nil {
		t.Fatal(err)
	}
	cs := server.RemoteChatSession{
		SessionID:           sessionID,
		ExpiresAtEpochMilli: validExp,
		PublicKeyBytes:      playerPubDER,
		KeySignature:        keySig,
	}
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatSessionUpdateSB, Data: server.EncodeChatSessionUpdatePacket(cs)}); err != nil {
		t.Fatalf("valid PlayChatSessionUpdateSB failed: %v", err)
	}
	_ = rec.take(t)

	// Message #0 (index 0, empty LastSeen) -> succeeds.
	nowMilli := time.Now().UnixMilli()
	sig0, err := server.SignChatMessagePayload(playerPriv, h.conn.Profile.UUID, sessionID, 0, 1001, nowMilli, "hello crypto", nil)
	if err != nil {
		t.Fatal(err)
	}
	pkt0 := server.EncodeServerboundChatPacket(server.ServerboundChatMessage{
		Message:             "hello crypto",
		TimestampEpochMilli: nowMilli,
		Salt:                1001,
		Signature:           &sig0,
	})
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatMessage, Data: pkt0}); err != nil {
		t.Fatalf("valid signed chat #0 failed: %v", err)
	}
	_ = rec.take(t)

	// Track sig0 in LastSeen, verify Message #1 (index 1) referencing sig0 with matching checksum -> succeeds.
	h.chatValidator.TrackPendingSignature(sig0)
	lsUpdate := server.LastSeenMessagesUpdate{
		Offset:       1,
		Acknowledged: [3]byte{0x01, 0x00, 0x00},
		Checksum:     server.LastSeenMessagesChecksum([][256]byte{sig0}),
	}
	ts1 := nowMilli + 1000
	sig1, err := server.SignChatMessagePayload(playerPriv, h.conn.Profile.UUID, sessionID, 1, 2002, ts1, "second chained msg", [][256]byte{sig0})
	if err != nil {
		t.Fatal(err)
	}
	pkt1 := server.EncodeServerboundChatPacket(server.ServerboundChatMessage{
		Message:             "second chained msg",
		TimestampEpochMilli: ts1,
		Salt:                2002,
		Signature:           &sig1,
		LastSeen:            lsUpdate,
	})
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatMessage, Data: pkt1}); err != nil {
		t.Fatalf("valid signed chat #1 with LastSeen failed: %v", err)
	}
	_ = rec.take(t)

	// Signed /say command (index 2) -> succeeds.
	ts2 := ts1 + 1000
	cmdSig2, err := server.SignChatMessagePayload(playerPriv, h.conn.Profile.UUID, sessionID, 2, 3003, ts2, "announcement", nil)
	if err != nil {
		t.Fatal(err)
	}
	signedSay := server.EncodeServerboundChatCommandSignedPacket(server.ServerboundSignedCommand{
		Command:             "say announcement",
		TimestampEpochMilli: ts2,
		Salt:                3003,
		ArgumentSignatures: []server.ArgumentSignatureEntry{
			{Name: "message", Signature: cmdSig2},
		},
	})
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatCommandSigned, Data: signedSay}); err != nil {
		t.Fatalf("valid signed /say command failed: %v", err)
	}
	_ = rec.take(t)

	// Non-chat unsigned command (/list) remains allowed.
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatCommand, Data: protocol.NewWriter(16).String("list").Bytes()}); err != nil {
		t.Fatalf("unsigned non-chat /list failed: %v", err)
	}
	_ = rec.take(t)

	// Unsigned chat-bearing command (/say sneaky) -> unsigned_chat disconnect.
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatCommand, Data: protocol.NewWriter(32).String("say sneaky").Bytes()}); !errors.Is(err, server.ErrUnsignedChat) {
		t.Fatalf("unsigned /say err = %v, want ErrUnsignedChat", err)
	}
	assertPlayDisconnectKey(t, rec, "multiplayer.disconnect.unsigned_chat")

	// Tampered chat content with valid signature for different text -> chat_validation_failed.
	ts3 := ts2 + 1000
	sig3, err := server.SignChatMessagePayload(playerPriv, h.conn.Profile.UUID, sessionID, 3, 4004, ts3, "original text", nil)
	if err != nil {
		t.Fatal(err)
	}
	tamperedPkt := server.EncodeServerboundChatPacket(server.ServerboundChatMessage{
		Message:             "tampered text",
		TimestampEpochMilli: ts3,
		Salt:                4004,
		Signature:           &sig3,
	})
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatMessage, Data: tamperedPkt}); !errors.Is(err, server.ErrChatValidationFailed) {
		t.Fatalf("tampered chat err = %v, want ErrChatValidationFailed", err)
	}
	assertPlayDisconnectKey(t, rec, "multiplayer.disconnect.chat_validation_failed")

	// Invalid PlayChatAckSB offset -> chat_validation_failed.
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChatAckSB, Data: server.EncodeChatAckPacket(5)}); !errors.Is(err, server.ErrChatValidationFailed) {
		t.Fatalf("invalid chat ack offset err = %v, want ErrChatValidationFailed", err)
	}
	assertPlayDisconnectKey(t, rec, "multiplayer.disconnect.chat_validation_failed")
}
