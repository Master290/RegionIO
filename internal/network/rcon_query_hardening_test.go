package network

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestQueryServerPerIPRateLimitAndChallengeCap(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	qs := NewQueryServer(nil, nil)
	qs.maxChallenges = 8
	qs.maxChallengesPerIP = 2
	qs.maxPacketsPerIPPerSec = 5
	qs.maxRateEntries = 4
	qs.now = func() time.Time { return now }

	// 1. Single IP rotating ephemeral ports cannot exceed maxChallengesPerIP (2).
	for port := 10001; port <= 10002; port++ {
		peer := fmt.Sprintf("198.51.100.1:%d", port)
		if _, err := qs.HandleQueryPacket(peer, EncodeQueryHandshakeRequest(uint32(port))); err != nil {
			t.Fatalf("handshake %s: %v", peer, err)
		}
	}
	if _, err := qs.HandleQueryPacket("198.51.100.1:10003", EncodeQueryHandshakeRequest(10003)); !errors.Is(err, ErrQueryChallengeTableFull) {
		t.Fatalf("3rd distinct port from same IP = %v, want ErrQueryChallengeTableFull", err)
	}
	// Another IP is unaffected and still gets a challenge.
	if _, err := qs.HandleQueryPacket("198.51.100.2:10001", EncodeQueryHandshakeRequest(20001)); err != nil {
		t.Fatalf("distinct IP handshake failed: %v", err)
	}

	// 2. Per-IP rate limit (5 pkt/s): 198.51.100.1 already sent 3 packets this second.
	// Packets 4 and 5 succeed (refreshing existing port); packet 6 is rate-limited.
	for i := 0; i < 2; i++ {
		if _, err := qs.HandleQueryPacket("198.51.100.1:10001", EncodeQueryHandshakeRequest(uint32(i+1))); err != nil {
			t.Fatalf("refresh %d within rate limit: %v", i, err)
		}
	}
	if _, err := qs.HandleQueryPacket("198.51.100.1:10001", EncodeQueryHandshakeRequest(99)); !errors.Is(err, ErrQueryRateLimited) {
		t.Fatalf("6th packet in 1s = %v, want ErrQueryRateLimited", err)
	}

	// 3. Spoofed-IP flood cannot grow rateLimits past maxRateEntries (4).
	for i := 3; i <= 4; i++ {
		peer := fmt.Sprintf("198.51.100.%d:10001", i)
		if _, err := qs.HandleQueryPacket(peer, EncodeQueryHandshakeRequest(uint32(i))); err != nil {
			t.Fatalf("handshake %s: %v", peer, err)
		}
	}
	if _, err := qs.HandleQueryPacket("198.51.100.5:10001", EncodeQueryHandshakeRequest(5)); !errors.Is(err, ErrQueryRateLimited) {
		t.Fatalf("rate table overflow peer = %v, want ErrQueryRateLimited", err)
	}
	qs.mu.Lock()
	rateLen := len(qs.rateLimits)
	qs.mu.Unlock()
	if rateLen != 4 {
		t.Fatalf("rateLimits len = %d, want 4", rateLen)
	}

	// After 1s window expires, stale rate entries are evicted and new IP succeeds.
	now = now.Add(2 * time.Second)
	if _, err := qs.HandleQueryPacket("198.51.100.5:10001", EncodeQueryHandshakeRequest(5)); err != nil {
		t.Fatalf("handshake after 1s rate window eviction: %v", err)
	}

	// 4. Malformed / oversized packets are rejected before amplifying.
	oversized := make([]byte, QueryMaxPacketLen+1)
	oversized[0], oversized[1], oversized[2] = QueryMagicByte0, QueryMagicByte1, QueryTypeHandshake
	if _, err := qs.HandleQueryPacket("198.51.100.5:10001", oversized); !errors.Is(err, ErrQueryPacketTooLarge) {
		t.Fatalf("oversized query packet = %v, want ErrQueryPacketTooLarge", err)
	}
	badHS := make([]byte, 10)
	badHS[0], badHS[1], badHS[2] = QueryMagicByte0, QueryMagicByte1, QueryTypeHandshake
	if _, err := qs.HandleQueryPacket("198.51.100.5:10001", badHS); !errors.Is(err, ErrQueryPacketTooLarge) {
		t.Fatalf("10-byte handshake = %v, want ErrQueryPacketTooLarge", err)
	}
	badStat := make([]byte, 13)
	badStat[0], badStat[1], badStat[2] = QueryMagicByte0, QueryMagicByte1, QueryTypeStat
	if _, err := qs.HandleQueryPacket("198.51.100.5:10001", badStat); !errors.Is(err, ErrQueryInvalidStatPacket) {
		t.Fatalf("13-byte stat packet = %v, want ErrQueryInvalidStatPacket", err)
	}

	// 5. After TTL expires, per-IP challenge counters are also evicted cleanly.
	now = now.Add(QueryChallengeTTL + time.Second)
	qs.evictExpired(now)
	qs.mu.Lock()
	cLen := len(qs.challenges)
	ipCLen := len(qs.ipChallenges)
	qs.mu.Unlock()
	if cLen != 0 || ipCLen != 0 {
		t.Fatalf("after TTL eviction: challenges=%d ipChallenges=%d, want 0, 0", cLen, ipCLen)
	}
}

func TestQueryServerFullStatAmplificationBound(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.MOTD = strings.Repeat("M", 1024)
	cfg.MaxPlayers = 300
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()

	for i := 0; i < 200; i++ {
		name := fmt.Sprintf("Player_%04d_Long", i)
		if _, err := srv.RegisterPlayer(server.Profile{
			UUID: server.OfflineUUID(name),
			Name: name,
		}, func(int32, []byte) error { return nil }); err != nil {
			t.Fatalf("RegisterPlayer %d: %v", i, err)
		}
	}

	qs := NewQueryServer(srv, nil)
	peer := "198.51.100.77:55555"
	hsResp, err := qs.HandleQueryPacket(peer, EncodeQueryHandshakeRequest(0x01020304))
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	_, tok, err := DecodeQueryHandshakeResponse(hsResp)
	if err != nil {
		t.Fatalf("decode handshake: %v", err)
	}
	fullRaw, err := qs.HandleQueryPacket(peer, EncodeQueryStatRequest(0x01020304, tok, true))
	if err != nil {
		t.Fatalf("full stat: %v", err)
	}
	if len(fullRaw) > QueryMaxResponseBytes {
		t.Fatalf("full stat len = %d, exceeds QueryMaxResponseBytes (%d)", len(fullRaw), QueryMaxResponseBytes)
	}
	parsed, err := DecodeFullStatResponse(fullRaw)
	if err != nil {
		t.Fatalf("DecodeFullStatResponse: %v", err)
	}
	if len(parsed.Values["hostname"]) > 256 {
		t.Fatalf("hostname len = %d, want <= 256", len(parsed.Values["hostname"]))
	}
	if len(parsed.Players) == 0 || len(parsed.Players) >= 200 {
		t.Fatalf("expected truncated player list fitting in MTU, got %d players", len(parsed.Players))
	}

	// DecodeFullStatResponse rejects excessive KV count.
	var craft bytes.Buffer
	craft.WriteByte(QueryTypeStat)
	craft.Write([]byte{0, 0, 0, 1})
	craft.Write([]byte{'s', 'p', 'l', 'i', 't', 'n', 'u', 'm', 0x00, 0x80, 0x00})
	for i := 0; i <= queryMaxFullStatKVs; i++ {
		craft.WriteString(fmt.Sprintf("k%d", i))
		craft.WriteByte(0)
		craft.WriteString("v")
		craft.WriteByte(0)
	}
	craft.WriteByte(0)
	if _, err := DecodeFullStatResponse(craft.Bytes()); err == nil {
		t.Fatal("expected DecodeFullStatResponse to reject excessive KV count")
	}
}

func TestQueryServerConcurrentFloodRace(t *testing.T) {
	qs := NewQueryServer(nil, nil)
	qs.maxChallenges = 32
	qs.maxChallengesPerIP = 4
	qs.maxPacketsPerIPPerSec = 20
	qs.maxRateEntries = 32

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				peer := fmt.Sprintf("203.0.113.%d:%d", (id*7+i)%24+1, 20000+i%6)
				resp, err := qs.HandleQueryPacket(peer, EncodeQueryHandshakeRequest(uint32(i+1)))
				if err == nil {
					if _, tok, decErr := DecodeQueryHandshakeResponse(resp); decErr == nil {
						_, _ = qs.HandleQueryPacket(peer, EncodeQueryStatRequest(uint32(i+1), tok, i%2 == 0))
					}
				}
				if i%10 == 0 {
					qs.evictExpired(time.Now())
				}
			}
		}(g)
	}
	wg.Wait()

	qs.mu.Lock()
	cLen := len(qs.challenges)
	rLen := len(qs.rateLimits)
	qs.mu.Unlock()
	if cLen > qs.maxChallenges {
		t.Fatalf("challenges len = %d > cap %d", cLen, qs.maxChallenges)
	}
	if rLen > qs.maxRateEntries {
		t.Fatalf("rateLimits len = %d > cap %d", rLen, qs.maxRateEntries)
	}
}

func TestRCONSlowlorisFloodAuthLockoutAndResponseCap(t *testing.T) {
	nowMu := sync.Mutex{}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	rconSrv, err := NewRCONServer(nil, "correct-horse", nil)
	if err != nil {
		t.Fatalf("NewRCONServer: %v", err)
	}
	rconSrv.authTimeout = 100 * time.Millisecond
	rconSrv.readTimeout = 200 * time.Millisecond
	rconSrv.writeTimeout = 150 * time.Millisecond
	rconSrv.maxPacketsPerSec = 4
	rconSrv.maxAuthFails = 2
	rconSrv.authFailWindow = 30 * time.Second
	rconSrv.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = rconSrv.ServeListener(ctx, ln)
	}()

	// 1. Slowloris trickle: send valid 4-byte length (100) then drip 1 byte every 25ms.
	// Server must close connection within authTimeout (~100ms).
	slowConn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("Dial(slowloris): %v", err)
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], 100)
	_, _ = slowConn.Write(hdr[:])
	closedCh := make(chan error, 1)
	go func() {
		var b [1]byte
		_ = slowConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, rErr := slowConn.Read(b[:])
		closedCh <- rErr
	}()
	slowStart := time.Now()
	for i := 0; i < 10; i++ {
		if _, wErr := slowConn.Write([]byte{'A'}); wErr != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if rErr := <-closedCh; rErr == nil {
		t.Fatal("expected slowloris RCON connection to be closed by server")
	}
	if elapsed := time.Since(slowStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("slowloris connection stayed open too long: %v", elapsed)
	}
	_ = slowConn.Close()

	// 2. Packet flood rate limit: auth + 3 commands = 4 packets OK, 5th packet closes connection.
	floodClient, err := DialRCON(ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("DialRCON(flood): %v", err)
	}
	if err := floodClient.Authenticate("correct-horse"); err != nil {
		t.Fatalf("flood Authenticate: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := floodClient.Execute(""); err != nil {
			t.Fatalf("flood Execute #%d within limit: %v", i+2, err)
		}
	}
	if _, err := floodClient.Execute(""); err == nil {
		t.Fatal("expected 5th packet in 1s to trigger RCON rate-limit disconnect")
	}
	_ = floodClient.Close()

	// 3. Per-IP auth-fail lockout after maxAuthFails (2) failures.
	for i := 0; i < 2; i++ {
		bad, err := DialRCON(ln.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("DialRCON(bad #%d): %v", i+1, err)
		}
		if err := bad.Authenticate("wrong"); !errors.Is(err, ErrRCONAuthFailed) {
			t.Fatalf("bad auth #%d = %v, want ErrRCONAuthFailed", i+1, err)
		}
		_ = bad.Close()
	}
	// Wait briefly for server releaseConn + recordAuthFailure to settle, then verify lockout rejects immediately.
	lockedConn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("Dial(locked): %v", err)
	}
	_ = lockedConn.SetReadDeadline(time.Now().Add(time.Second))
	var one [1]byte
	if _, err := lockedConn.Read(one[:]); err == nil {
		t.Fatal("expected locked-out IP to be closed immediately without reading auth")
	}
	_ = lockedConn.Close()

	// Advance mock clock past authFailWindow -> IP can authenticate again.
	nowMu.Lock()
	now = now.Add(31 * time.Second)
	nowMu.Unlock()
	okClient, err := DialRCON(ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("DialRCON(post-lockout): %v", err)
	}
	if err := okClient.Authenticate("correct-horse"); err != nil {
		t.Fatalf("Authenticate after lockout expiry: %v", err)
	}
	_ = okClient.Close()

	cancel()
	<-srvDone

	// 4. RCONClient.Execute bounds total reassembled response to RCONMaxResponseBytes.
	cPipe, sPipe := net.Pipe()
	defer cPipe.Close()
	defer sPipe.Close()
	go func() {
		pkt, err := decodeRCONPacket(sPipe, RCONMaxFrameLength)
		if err != nil {
			return
		}
		chunk := strings.Repeat("Z", RCONMaxResponseChunk)
		// Send more chunks than RCONMaxResponseBytes allows.
		for i := 0; i < RCONMaxResponseBytes/RCONMaxResponseChunk+4; i++ {
			if _, wErr := sPipe.Write(EncodeRCONPacket(RCONPacket{
				RequestID: pkt.RequestID,
				Type:      RCONTypeResponseValue,
				Payload:   chunk,
			})); wErr != nil {
				return
			}
		}
	}()
	rc := NewRCONClient(cPipe)
	if _, err := rc.Execute("huge"); !errors.Is(err, ErrRCONResponseTooLarge) {
		t.Fatalf("RCONClient.Execute(unbounded response) = %v, want ErrRCONResponseTooLarge", err)
	}
}

func TestNetworkDecoderEdgeCasesAndAllocBounds(t *testing.T) {
	// 1. DecodeCommandTreePacket rejects inflated node count on 3-byte input without huge allocation.
	treePayload := protocol.NewWriter(8).VarInt(65536).Bytes()
	if _, _, err := DecodeCommandTreePacket(treePayload); err == nil {
		t.Fatal("expected DecodeCommandTreePacket to reject inflated node count on 3-byte payload")
	}
	// Inflated childCount on truncated node.
	childPayload := protocol.NewWriter(16).VarInt(2).Byte(0).VarInt(2).Bytes()
	if _, _, err := DecodeCommandTreePacket(childPayload); err == nil {
		t.Fatal("expected DecodeCommandTreePacket to reject inflated childCount")
	}

	// 2. DecodeCommandSuggestionsPacket rejects inflated suggestion count before allocating.
	suggPayload := protocol.NewWriter(16).VarInt(1).VarInt(0).VarInt(1).VarInt(4096).Bytes()
	if _, _, _, _, err := DecodeCommandSuggestionsPacket(protocol.NewReader(suggPayload)); err == nil {
		t.Fatal("expected DecodeCommandSuggestionsPacket to reject inflated count")
	}

	// 3. DecodeCommandSuggestionSBPacket rejects >32500 chars and trailing bytes.
	tooLongCmd := protocol.NewWriter(32600).VarInt(1).String(strings.Repeat("a", maxCommandSuggestionLen+1)).Bytes()
	if _, _, err := DecodeCommandSuggestionSBPacket(protocol.NewReader(tooLongCmd)); err == nil {
		t.Fatal("expected DecodeCommandSuggestionSBPacket to reject >32500-char command")
	}
	trailingSugg := protocol.NewWriter(16).VarInt(1).String("/help").Byte(0xFF).Bytes()
	if _, _, err := DecodeCommandSuggestionSBPacket(protocol.NewReader(trailingSugg)); err == nil {
		t.Fatal("expected DecodeCommandSuggestionSBPacket to reject trailing bytes")
	}

	// 4. DecodeShowDialogPacket enforces network NBT quota and rejects trailing bytes.
	validInline := append(protocol.NewWriter(4).VarInt(0).Bytes(), nbt.Marshal(&nbt.Compound{})...)
	if isInline, _, _, err := DecodeShowDialogPacket(validInline); err != nil || !isInline {
		t.Fatalf("DecodeShowDialogPacket(valid inline) = (%v, %v), want (true, nil)", isInline, err)
	}
	if _, _, _, err := DecodeShowDialogPacket(append(validInline, 0x01)); err == nil {
		t.Fatal("expected DecodeShowDialogPacket to reject trailing bytes after inline NBT")
	}
	// Crafted inline NBT bomb (giant ByteArray header > DefaultNetworkQuota).
	var bomb bytes.Buffer
	bomb.WriteByte(0)    // holderID = 0 (inline)
	bomb.WriteByte(0x0a) // TAG_Compound
	bomb.WriteByte(0x07) // TAG_Byte_Array
	bomb.Write([]byte{0x00, 0x01, 'b'})
	bomb.Write([]byte{0x01, 0x00, 0x00, 0x00}) // 16 MiB > 2 MiB quota
	if _, _, _, err := DecodeShowDialogPacket(bomb.Bytes()); err == nil {
		t.Fatal("expected DecodeShowDialogPacket to reject NBT bomb exceeding network quota")
	}

	// 5. handleChatCommand rejects trailing bytes in unsigned PlayChatCommand.
	cServer, cClient := net.Pipe()
	defer cServer.Close()
	defer cClient.Close()
	h := &handler{conn: NewConn(cServer)}
	trailingCmd := protocol.NewWriter(16).String("list").Byte(0x42).Bytes()
	if err := h.handleChatCommand(protocol.Packet{ID: protocol.PlayChatCommand, Data: trailingCmd}); err == nil {
		t.Fatal("expected handleChatCommand to reject trailing bytes")
	}

	// 6. PlayChunkBatchReceivedSB rejects NaN / +Inf / -Inf.
	for _, badFloat := range []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1))} {
		w := protocol.NewWriter(4).Float32(badFloat)
		if err := h.handlePlay(protocol.Packet{ID: protocol.PlayChunkBatchReceivedSB, Data: w.Bytes()}); err == nil {
			t.Fatalf("expected PlayChunkBatchReceivedSB(%v) to return error", badFloat)
		}
	}
}
