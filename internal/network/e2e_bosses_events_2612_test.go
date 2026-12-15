package network

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

// bossEventHarness runs a real TCP network.Listener backed by a flat world
// server and provides deterministic packet capture and protocol 775 helpers.
type bossEventHarness struct {
	t        *testing.T
	srv      *server.Server
	cache    *world.Cache
	addr     string
	shutdown func()
}

func newBossEventHarness(t *testing.T, seed int64, diff server.Difficulty) *bossEventHarness {
	t.Helper()
	worldDir := t.TempDir()
	store, err := world.NewStoreForSeed(worldDir, seed)
	if err != nil {
		t.Fatalf("NewStoreForSeed: %v", err)
	}
	cache := world.NewCacheWithLimit(256, world.GenerateFlat, store, 0)
	port := freeLocalPort(t)
	cfg := server.DefaultConfig()
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.WorldDir = worldDir
	cfg.WorldSeed = seed
	cfg.MaxPlayers = 10
	cfg.MaxViewDistance = 8
	cfg.CompressionThreshold = 256

	srv, err := server.NewWithCacheAndStore(cfg, cache, store)
	if err != nil {
		_ = store.Close()
		t.Fatalf("NewWithCacheAndStore: %v", err)
	}
	srv.SetDifficulty(diff)
	srv.SetSimulationDistance(6)

	ctx, cancel := context.WithCancel(context.Background())
	listener := NewListener(srv, slog.New(slog.NewTextHandler(io.Discard, nil)))
	done := make(chan error, 1)
	go func() {
		done <- listener.ListenAndServe(ctx)
	}()

	addr := net.JoinHostPort(cfg.Host, itoaPort(port))
	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Errorf("listener did not shut down within 5s")
			}
			loopDone := srv.TickLoopDone()
			_ = srv.RequestStop()
			if loopDone != nil {
				select {
				case <-loopDone:
				case <-time.After(15 * time.Second):
					t.Errorf("serverTickLoop did not stop within 15s")
				}
			}
			srv.Close()
			_ = store.Close()
		})
	}
	t.Cleanup(shutdown)

	return &bossEventHarness{
		t:        t,
		srv:      srv,
		cache:    cache,
		addr:     addr,
		shutdown: shutdown,
	}
}

// bossEventClient wraps a live TCP protocol 775 client connection with a
// race-free background packet recorder so tests can wait for packets without
// polling sleeps.
type bossEventClient struct {
	t        *testing.T
	conn     *Conn
	entityID int32
	name     string

	mu       sync.Mutex
	pkts     []protocol.Packet
	notifyCh chan struct{}
	stopCh   chan struct{}
	doneCh   chan struct{}
}

func (h *bossEventHarness) connectPlayClient(name string, viewDist int32) (*bossEventClient, *server.PlayerSession) {
	h.t.Helper()
	conn := dialServerWithRetry(h.t, h.addr)
	runE2ELoginAndConfiguration(h.t, conn, name, int(viewDist))
	wantChunks := int((2*viewDist + 1) * (2*viewDist + 1))
	joinPkts, _, _, _ := collectPlayJoinAndChunks(h.t, conn, wantChunks)
	_ = conn.raw.SetDeadline(time.Time{})
	if err := conn.Send(protocol.PlayPlayerLoaded, nil); err != nil {
		h.t.Fatalf("send PlayPlayerLoaded: %v", err)
	}
	if len(joinPkts) == 0 || joinPkts[0].ID != protocol.PlayLogin {
		h.t.Fatalf("expected PlayLogin as first packet, got %d packets", len(joinPkts))
	}
	login := decodePlayLoginPacket(h.t, joinPkts[0].Body())

	cli := &bossEventClient{
		t:        h.t,
		conn:     conn,
		entityID: login.EntityID,
		name:     name,
		notifyCh: make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	go cli.readLoop()
	h.t.Cleanup(cli.close)

	var sess *server.PlayerSession
	waitForBossCondition(h.t, 3*time.Second, "player session registered", func() bool {
		sess = h.srv.PlayerByName(name)
		return sess != nil && sess.IsJoined()
	})
	return cli, sess
}

func (c *bossEventClient) readLoop() {
	defer close(c.doneCh)
	for {
		select {
		case <-c.stopCh:
			return
		default:
		}
		pkt, err := readPlayPacketWithTimeout(c.conn, 100*time.Millisecond)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		handleBackgroundClientPackets(c.conn, pkt)
		c.mu.Lock()
		c.pkts = append(c.pkts, pkt)
		c.mu.Unlock()
		select {
		case c.notifyCh <- struct{}{}:
		default:
		}
	}
}

func (c *bossEventClient) close() {
	select {
	case <-c.stopCh:
		return
	default:
		close(c.stopCh)
	}
	_ = c.conn.Close()
	<-c.doneCh
}

func (c *bossEventClient) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pkts)
}

func (c *bossEventClient) waitForPacket(since int, timeout time.Duration, desc string, match func(protocol.Packet) bool) protocol.Packet {
	c.t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	cursor := since
	for {
		c.mu.Lock()
		for cursor < len(c.pkts) {
			p := c.pkts[cursor]
			cursor++
			if match(p) {
				c.mu.Unlock()
				return p
			}
		}
		c.mu.Unlock()

		select {
		case <-c.notifyCh:
		case <-deadline.C:
			c.t.Fatalf("timed out waiting for packet: %s (inspected %d packets since #%d)", desc, cursor-since, since)
		case <-c.doneCh:
			c.t.Fatalf("client %s disconnected while waiting for packet: %s", c.name, desc)
		}
	}
}

func (c *bossEventClient) snapshotPackets(since int) []protocol.Packet {
	c.mu.Lock()
	defer c.mu.Unlock()
	if since >= len(c.pkts) {
		return nil
	}
	out := make([]protocol.Packet, len(c.pkts)-since)
	copy(out, c.pkts[since:])
	return out
}

func (c *bossEventClient) sendMovePos(x, y, z float64, onGround bool) {
	c.t.Helper()
	var flags byte
	if onGround {
		flags = 0x01
	}
	w := protocol.NewWriter(32).Float64(x).Float64(y).Float64(z).Byte(flags)
	if err := c.conn.SendWriter(protocol.PlayMovePos, w); err != nil {
		c.t.Fatalf("send PlayMovePos(%.2f,%.2f,%.2f): %v", x, y, z, err)
	}
}

func (c *bossEventClient) sendSetCarriedItem(slot int16) {
	c.t.Helper()
	w := protocol.NewWriter(2).Uint16(uint16(slot))
	if err := c.conn.SendWriter(protocol.PlaySetCarriedItem, w); err != nil {
		c.t.Fatalf("send PlaySetCarriedItem(%d): %v", slot, err)
	}
}

func (c *bossEventClient) sendUseItem(hand, seq int32) {
	c.t.Helper()
	w := protocol.NewWriter(20).VarInt(hand).VarInt(seq).Float32(0).Float32(0)
	if err := c.conn.SendWriter(protocol.PlayUseItem, w); err != nil {
		c.t.Fatalf("send PlayUseItem(hand=%d, seq=%d): %v", hand, seq, err)
	}
}

func (c *bossEventClient) sendUseItemOn(hand int32, x, y, z int, face, seq int32) {
	c.t.Helper()
	w := protocol.NewWriter(32).
		VarInt(hand).
		Position(x, y, z).
		VarInt(face).
		Float32(0.5).
		Float32(0.5).
		Float32(0.5).
		Bool(false).
		Bool(false).
		VarInt(seq)
	if err := c.conn.SendWriter(protocol.PlayUseItemOn, w); err != nil {
		c.t.Fatalf("send PlayUseItemOn(hand=%d pos=(%d,%d,%d) face=%d seq=%d): %v", hand, x, y, z, face, seq, err)
	}
}

func (c *bossEventClient) sendAttack(entityID int32) {
	c.t.Helper()
	sendAttackEntity2612(c.t, c.conn, entityID)
}

func waitForBossCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for condition: %s", desc)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// --- Protocol 775 Wire Decoders for Boss & Event Assertions ---

type bossDecodedAddEntity struct {
	EntityID int32
	UUID     [16]byte
	TypeID   int32
	X, Y, Z  float64
}

func decodeBossAddEntity(pkt protocol.Packet) (bossDecodedAddEntity, bool) {
	if pkt.ID != protocol.PlayAddEntity {
		return bossDecodedAddEntity{}, false
	}
	r := pkt.Body()
	var out bossDecodedAddEntity
	var err error
	if out.EntityID, err = r.VarInt(); err != nil {
		return bossDecodedAddEntity{}, false
	}
	if out.UUID, err = r.UUID(); err != nil {
		return bossDecodedAddEntity{}, false
	}
	if out.TypeID, err = r.VarInt(); err != nil {
		return bossDecodedAddEntity{}, false
	}
	if out.X, err = r.Float64(); err != nil {
		return bossDecodedAddEntity{}, false
	}
	if out.Y, err = r.Float64(); err != nil {
		return bossDecodedAddEntity{}, false
	}
	if out.Z, err = r.Float64(); err != nil {
		return bossDecodedAddEntity{}, false
	}
	return out, true
}

func decodeSoundName(pkt protocol.Packet) (string, bool) {
	if pkt.ID != protocol.PlaySound {
		return "", false
	}
	r := pkt.Body()
	holderID, err := r.VarInt()
	if err != nil || holderID != 0 {
		return "", false
	}
	name, err := r.String()
	if err != nil {
		return "", false
	}
	return name, true
}

func decodeRemoveEntities(pkt protocol.Packet) ([]int32, bool) {
	if pkt.ID != protocol.PlayRemoveEntities {
		return nil, false
	}
	r := pkt.Body()
	cnt, err := r.VarInt()
	if err != nil || cnt < 0 || cnt > 4096 {
		return nil, false
	}
	ids := make([]int32, cnt)
	for i := range ids {
		id, err := r.VarInt()
		if err != nil {
			return nil, false
		}
		ids[i] = id
	}
	return ids, true
}

func decodeBlockUpdatePacket(pkt protocol.Packet) (x, y, z int, state uint16, ok bool) {
	if pkt.ID != protocol.PlayBlockUpdate {
		return 0, 0, 0, 0, false
	}
	r := pkt.Body()
	var err error
	x, y, z, err = r.Position()
	if err != nil {
		return 0, 0, 0, 0, false
	}
	st, err := r.VarInt()
	if err != nil {
		return 0, 0, 0, 0, false
	}
	return x, y, z, uint16(st), true
}

func decodeSetHealthPacket(pkt protocol.Packet) (health float32, food int32, saturation float32, ok bool) {
	if pkt.ID != protocol.PlaySetHealth {
		return 0, 0, 0, false
	}
	r := pkt.Body()
	var err error
	if health, err = r.Float32(); err != nil {
		return 0, 0, 0, false
	}
	if food, err = r.VarInt(); err != nil {
		return 0, 0, 0, false
	}
	if saturation, err = r.Float32(); err != nil {
		return 0, 0, 0, false
	}
	return health, food, saturation, true
}

func decodeHurtAnimationPacket(pkt protocol.Packet) (entityID int32, yaw float32, ok bool) {
	if pkt.ID != protocol.PlayHurtAnimation {
		return 0, 0, false
	}
	r := pkt.Body()
	var err error
	if entityID, err = r.VarInt(); err != nil {
		return 0, 0, false
	}
	if yaw, err = r.Float32(); err != nil {
		return 0, 0, false
	}
	return entityID, yaw, true
}

func decodeDamageEventPacket(pkt protocol.Packet) (entityID int32, ok bool) {
	if pkt.ID != protocol.PlayDamageEvent {
		return 0, false
	}
	r := pkt.Body()
	var err error
	if entityID, err = r.VarInt(); err != nil {
		return 0, false
	}
	return entityID, true
}

func decodeEntityEventPacket(pkt protocol.Packet) (entityID int32, status byte, ok bool) {
	if pkt.ID != protocol.PlayEntityEvent {
		return 0, 0, false
	}
	r := pkt.Body()
	var err error
	if entityID, err = r.Int32(); err != nil {
		return 0, 0, false
	}
	if status, err = r.ReadByte(); err != nil {
		return 0, 0, false
	}
	return entityID, status, true
}

func decodeItemEntityData(pkt protocol.Packet) (entityID int32, itemID int32, count int32, ok bool) {
	if pkt.ID != protocol.PlaySetEntityData {
		return 0, 0, 0, false
	}
	r := pkt.Body()
	var err error
	if entityID, err = r.VarInt(); err != nil {
		return 0, 0, 0, false
	}
	for r.Remaining() > 0 {
		idx, err := r.ReadByte()
		if err != nil || idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			break
		}
		if idx == 8 && ser == 7 { // ItemEntity.DATA_ITEM
			st, _, _, err := server.ReadSlotWithArmorTrim(r)
			if err != nil {
				return 0, 0, 0, false
			}
			return entityID, st.ResolvedItemID(), st.Count, true
		}
		break
	}
	return 0, 0, 0, false
}

func mustNamedBlockState(t *testing.T, name string) uint16 {
	t.Helper()
	st, ok := world.BlockStateByName(name, nil)
	if !ok {
		t.Fatalf("BlockStateByName(%q) not found", name)
	}
	return st
}

func mustBossItemID(t *testing.T, name string) int32 {
	t.Helper()
	id, ok := world.ItemNameToID(name)
	if !ok {
		t.Fatalf("ItemNameToID(%q) not found", name)
	}
	return id
}

func paceTicks(tick int) {
	if tick > 0 && tick%20 == 0 {
		time.Sleep(1 * time.Millisecond)
	}
}

func slayEntityOverTCP(t *testing.T, srv *server.Server, cli *bossEventClient, sess *server.PlayerSession, entityID int32, surfaceY float64) {
	t.Helper()
	for attempt := 0; attempt < 30; attempt++ {
		ent := srv.Entities().Get(entityID)
		if ent == nil || srv.MobHealth(entityID) <= 0 {
			return
		}
		// With the unified tick loop advancing gameTime > 0, vanilla 10-tick mob
		// hurt invulnerability and melee attack cooldown are both active. Wait
		// for sufficient attack charge before swinging so full-damage hits land
		// cleanly instead of resetting the cooldown during hurt invulnerability.
		wantScale := float32(0.75)
		if attempt > 0 {
			wantScale = 0.9
		}
		if sess.CurrentAttackStrengthScale(0.5) < wantScale {
			chargeDeadline := time.Now().Add(700 * time.Millisecond)
			for sess.CurrentAttackStrengthScale(0.5) < wantScale && time.Now().Before(chargeDeadline) {
				e := srv.Entities().Get(entityID)
				if e == nil || srv.MobHealth(entityID) <= 0 {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			ent = srv.Entities().Get(entityID)
			if ent == nil || srv.MobHealth(entityID) <= 0 {
				return
			}
		}
		moveClientNearEntity(cli, sess, ent, surfaceY)
		cli.sendAttack(entityID)
		deadline := time.Now().Add(40 * time.Millisecond)
		for time.Now().Before(deadline) {
			e := srv.Entities().Get(entityID)
			if e == nil || srv.MobHealth(entityID) <= 0 {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	waitForBossCondition(t, 2*time.Second, fmt.Sprintf("entity %d slain", entityID), func() bool {
		e := srv.Entities().Get(entityID)
		return e == nil || srv.MobHealth(entityID) <= 0
	})
}

func decodeSetEntityMotion(pkt protocol.Packet) (entityID int32, vx, vy, vz float64, ok bool) {
	if pkt.ID != protocol.PlaySetEntityMotion {
		return 0, 0, 0, 0, false
	}
	r := pkt.Body()
	var err error
	if entityID, err = r.VarInt(); err != nil {
		return 0, 0, 0, 0, false
	}
	if vx, vy, vz, err = r.LPVec3(); err != nil {
		return 0, 0, 0, 0, false
	}
	return entityID, vx, vy, vz, true
}

func moveClientNearEntity(cli *bossEventClient, sess *server.PlayerSession, ent *world.Entity, surfaceY float64) {
	cli.t.Helper()
	tx := ent.X - 1.5
	ty := ent.Y
	if ty < surfaceY {
		ty = surfaceY
	}
	tz := ent.Z
	cli.sendMovePos(tx, ty, tz, true)
	waitForBossCondition(cli.t, 2*time.Second, fmt.Sprintf("player moved near entity %d", ent.ID), func() bool {
		snap := sess.Snapshot()
		dx := snap.X - tx
		dz := snap.Z - tz
		return dx*dx+dz*dz < 0.25
	})
}

// =============================================================================
// 1. E2E Raid: Ominous Bottle -> Bad Omen -> Raid Omen -> 5 Waves -> Hero of the Village
// =============================================================================

func TestE2ERaidOminousBottleToHeroOfTheVillage2612(t *testing.T) {
	h := newBossEventHarness(t, 26124801, server.DifficultyNormal)
	surfaceY := world.FlatSurfaceY + 1

	// Build a village POI at (0, surfaceY, 0): bed + lectern workstation + villager.
	bedState := mustNamedBlockState(t, "minecraft:red_bed")
	lecternState := mustNamedBlockState(t, "minecraft:lectern")
	h.cache.SetBlock(0, surfaceY, 0, bedState)
	h.cache.SetBlock(2, surfaceY, 0, lecternState)
	villagerID, err := h.srv.SpawnMobInDimension(world.DimensionOverworld, 1.5, float64(surfaceY), 1.5, server.MobTypeVillager)
	if err != nil || villagerID <= 0 {
		t.Fatalf("SpawnMobInDimension(villager): id=%d err=%v", villagerID, err)
	}

	// Connect real TCP protocol 775 client with viewDist=4 so raiders spawning
	// 20..32 blocks away are always inside tracked chunks and emit PlayAddEntity.
	cli, sess := h.connectPlayClient("RaidHero", 4)
	if err := h.srv.SetPlayerGameMode(sess, server.GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}

	// Equip hotbar slot 0 with Ominous Bottle (amp=0 -> Bad Omen I -> 5 Normal waves),
	// slot 1 with a Sharpness V Netherite Sword, plus Resistance IV & Strength so
	// combat over TCP stays fast and deterministic.
	slot0 := world.HotbarContainerOffset
	slot1 := world.HotbarContainerOffset + 1
	sess.SetInventorySlot(slot0, world.NewNamedItemStack(server.ItemOminousBottle, 1))
	server.SetSlotOminousBottleAmplifier(sess, slot0, 0)
	sess.SetInventorySlot(slot1, world.NewNamedItemStack("minecraft:netherite_sword", 1))
	server.SetSlotItemMeta(sess, slot1, server.ItemMeta{
		Enchantments: map[string]int{"minecraft:sharpness": 5},
	})
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectResistance, 12000, 4))
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectStrength, 12000, 10))

	// Move player just outside the 48-block village detection radius before drinking
	// so Bad Omen -> Raid Omen conversion is triggered specifically by entering the village.
	cli.sendMovePos(56.5, float64(surfaceY), 0.5, true)
	waitForBossCondition(t, 2*time.Second, "player outside village", func() bool {
		return math.Abs(sess.Snapshot().X-56.5) < 0.5
	})

	// Drink Ominous Bottle via TCP PlayUseItem (0x43) -> verify Bad Omen packet over TCP.
	mBadOmen := cli.mark()
	cli.sendSetCarriedItem(0)
	cli.sendUseItem(server.HandMain, 1)
	cli.waitForPacket(mBadOmen, 3*time.Second, "PlayUpdateMobEffect(minecraft:bad_omen)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayUpdateMobEffect {
			return false
		}
		eid, inst, _, err := server.DecodeUpdateMobEffectPacket(p.Body())
		return err == nil && eid == cli.entityID && inst.ID == server.EffectBadOmen
	})

	// Enter the village via TCP PlayMovePos -> Bad Omen converts to Raid Omen!
	mRaidOmen := cli.mark()
	cli.sendMovePos(4.5, float64(surfaceY), 4.5, true)
	waitForBossCondition(t, 2*time.Second, "player inside village", func() bool {
		return math.Abs(sess.Snapshot().X-4.5) < 0.5
	})
	h.srv.TickRaids()

	cli.waitForPacket(mRaidOmen, 3*time.Second, "PlayRemoveMobEffect(minecraft:bad_omen)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayRemoveMobEffect {
			return false
		}
		eid, effID, err := server.DecodeRemoveMobEffectPacket(p.Body())
		return err == nil && eid == cli.entityID && effID == server.EffectBadOmen
	})
	cli.waitForPacket(mRaidOmen, 3*time.Second, "PlayUpdateMobEffect(minecraft:raid_omen)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayUpdateMobEffect {
			return false
		}
		eid, inst, _, err := server.DecodeUpdateMobEffectPacket(p.Body())
		return err == nil && eid == cli.entityID && inst.ID == server.EffectRaidOmen
	})

	// Advance Raid Omen countdown (600 ticks) -> Raid starts!
	mRaidStart := cli.mark()
	for i := 0; i < int(server.RaidOmenDurationTicks)+5; i++ {
		h.srv.TickPlayerEffects(sess)
		h.srv.TickRaids()
		paceTicks(i)
		if len(h.srv.ActiveRaids()) > 0 {
			break
		}
	}
	raids := h.srv.ActiveRaids()
	if len(raids) != 1 {
		t.Fatalf("ActiveRaids count = %d, want 1", len(raids))
	}
	raidID := raids[0].ID

	// Verify Raid Boss Bar ADD packet (red, notched_10, "Raid") + Raid Horn sound over TCP.
	addBarPkt := cli.waitForPacket(mRaidStart, 3*time.Second, "PlayBossEvent ADD (Raid)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayBossEvent {
			return false
		}
		ev, err := server.DecodeBossEventPacket(p.Body())
		return err == nil &&
			ev.Operation == server.BossEventOpAdd &&
			ev.Color == server.BossBarColorRed &&
			ev.Overlay == server.BossBarOverlayNotched10 &&
			strings.Contains(ev.Name.PlainText(), "Raid")
	})
	addBarEv, err := server.DecodeBossEventPacket(addBarPkt.Body())
	if err != nil {
		t.Fatalf("DecodeBossEventPacket(ADD): %v", err)
	}
	raidBarUUID := addBarEv.UUID

	cli.waitForPacket(mRaidStart, 3*time.Second, "PlaySound(minecraft:event.raid.horn)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == "minecraft:event.raid.horn"
	})

	// Switch to Netherite Sword and clear all 5 Normal waves via real TCP PlayAttackSB.
	cli.sendSetCarriedItem(1)
	seenRaiderTypes := make(map[string]bool)
	seenTCPAddEntities := 0

	for wave := 1; wave <= 5; wave++ {
		mWave := cli.mark()
		// Advance pre-wave warmup ticks until wave spawns.
		for tick := 0; tick < int(server.RaidPreWaveWarmupTicks)+10; tick++ {
			h.srv.TickRaids()
			paceTicks(tick)
			rSnap, ok := h.srv.RaidByID(raidID)
			if ok && rSnap.GroupsSpawned >= wave && len(rSnap.Raiders) > 0 {
				break
			}
		}
		rSnap, ok := h.srv.RaidByID(raidID)
		if !ok || rSnap.GroupsSpawned < wave || len(rSnap.Raiders) == 0 {
			t.Fatalf("wave %d did not spawn: ok=%v snap=%+v", wave, ok, rSnap)
		}

		// Record raider types and verify PlayAddEntity arrived over TCP for spawned raiders.
		raiderIDs := make([]int32, 0, len(rSnap.Raiders))
		for eid, rs := range rSnap.Raiders {
			seenRaiderTypes[rs.TypeName] = true
			raiderIDs = append(raiderIDs, eid)
		}
		firstRaiderID := raiderIDs[0]
		cli.waitForPacket(mWave, 3*time.Second, fmt.Sprintf("PlayAddEntity wave %d raider %d", wave, firstRaiderID), func(p protocol.Packet) bool {
			ae, ok := decodeBossAddEntity(p)
			return ok && ae.EntityID == firstRaiderID
		})
		seenTCPAddEntities++

		// Defeat every raider in this wave via TCP PlayAttackSB.
		for _, rid := range raiderIDs {
			slayEntityOverTCP(t, h.srv, cli, sess, rid, float64(surfaceY))
		}
	}

	// Verify all 5 canonical raider types appeared across the 5 Normal waves.
	for _, wantType := range []string{
		server.MobTypePillager,
		server.MobTypeVindicator,
		server.MobTypeEvoker,
		server.MobTypeWitch,
		server.MobTypeRavager,
	} {
		if !seenRaiderTypes[wantType] {
			t.Fatalf("expected raider type %q across 5 Normal waves, saw %v", wantType, seenRaiderTypes)
		}
	}
	if seenTCPAddEntities < 5 {
		t.Fatalf("expected >=5 wave TCP PlayAddEntity checks, got %d", seenTCPAddEntities)
	}

	// Verify Raid Victory, Hero of the Village effect over TCP, Victory boss bar
	// update, and boss bar removal after celebration ticks.
	h.srv.TickRaids()
	waitForBossCondition(t, 3*time.Second, "raid reaches Victory", func() bool {
		rSnap, ok := h.srv.RaidByID(raidID)
		return ok && rSnap.Status == server.RaidStatusVictory
	})

	cli.waitForPacket(mRaidStart, 3*time.Second, "PlayUpdateMobEffect(minecraft:hero_of_the_village)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayUpdateMobEffect {
			return false
		}
		eid, inst, _, err := server.DecodeUpdateMobEffectPacket(p.Body())
		return err == nil && eid == cli.entityID && inst.ID == server.EffectHeroOfTheVillage
	})

	cli.waitForPacket(mRaidStart, 3*time.Second, "PlayBossEvent UPDATE_NAME (Raid - Victory)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayBossEvent {
			return false
		}
		ev, err := server.DecodeBossEventPacket(p.Body())
		return err == nil &&
			ev.UUID == raidBarUUID &&
			ev.Operation == server.BossEventOpUpdateName &&
			strings.Contains(ev.Name.PlainText(), "Victory")
	})

	mRemoveBar := cli.mark()
	for i := 0; i < int(server.RaidPostEndCelebrationTicks)+5; i++ {
		h.srv.TickRaids()
		paceTicks(i)
		if _, exists := h.srv.RaidByID(raidID); !exists {
			break
		}
	}
	cli.waitForPacket(mRemoveBar, 3*time.Second, "PlayBossEvent REMOVE (Raid)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayBossEvent {
			return false
		}
		ev, err := server.DecodeBossEventPacket(p.Body())
		return err == nil && ev.UUID == raidBarUUID && ev.Operation == server.BossEventOpRemove
	})
}

// =============================================================================
// 2. E2E Ancient City: Sculk Sensor + Sculk Shrieker -> Warden -> Sonic Boom -> Sculk Catalyst
// =============================================================================

func TestE2EAncientCityShriekerWardenSonicBoom2612(t *testing.T) {
	h := newBossEventHarness(t, 26124802, server.DifficultyNormal)
	surfaceY := world.FlatSurfaceY + 1
	dim := world.DimensionOverworld

	// Build Ancient City setup:
	// - Sculk Sensor at (-6, surfaceY, 0) (tested via player step vibration)
	// - Natural can_summon=true Sculk Shrieker at (6, surfaceY, 0)
	// - Solid 3-high stone wall at x=10, z=-3..3 so after emerging, the Warden's
	//   melee path to a player at x=13 is blocked -> triggers Sonic Boom through wall!
	sensorX, sensorY, sensorZ := -6, surfaceY, 0
	shriekerX, shriekerY, shriekerZ := 6, surfaceY, 0
	h.cache.SetBlock(sensorX, sensorY, sensorZ, server.SculkSensorBlockState(server.SculkSensorPhaseInactive, 0, false))
	h.cache.SetBlock(shriekerX, shriekerY, shriekerZ, server.SculkShriekerBlockState(true, false, false))
	stone := world.StateStone
	for z := -3; z <= 3; z++ {
		for y := surfaceY; y <= surfaceY+3; y++ {
			h.cache.SetBlock(10, y, z, stone)
		}
	}

	cli, sess := h.connectPlayClient("DeepDarkScout", 2)
	if err := h.srv.SetPlayerGameMode(sess, server.GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	h.srv.SetPlayerHealth(sess, 20.0, 20, 5.0)

	// Step 1: Walk near Sculk Sensor via TCP PlayMovePos -> triggers vibration -> sensor activates!
	mSensor := cli.mark()
	cli.sendMovePos(-4.5, float64(surfaceY), 0.5, true)
	waitForBossCondition(t, 2*time.Second, "player moved near sculk sensor", func() bool {
		return math.Abs(sess.Snapshot().X-(-4.5)) < 0.5
	})
	for i := 0; i < 6; i++ {
		h.srv.TickAllSculk()
	}
	cli.waitForPacket(mSensor, 3*time.Second, "PlayBlockUpdate(sculk_sensor active)", func(p protocol.Packet) bool {
		bx, by, bz, st, ok := decodeBlockUpdatePacket(p)
		if !ok || bx != sensorX || by != sensorY || bz != sensorZ {
			return false
		}
		phase, power, _, _, _, isSensor := server.ParseSculkSensorState(st)
		return isSensor && phase == server.SculkSensorPhaseActive && power > 0
	})

	// Step 2: Trigger Sculk Shrieker warnings 1..4 via TCP PlayMovePos stepping on shrieker.
	expectedWarnSounds := map[int]string{
		1: server.SoundWardenNearbyClose,
		2: server.SoundWardenNearbyCloser,
		3: server.SoundWardenNearbyClosest,
	}
	for wantLevel := 1; wantLevel <= 4; wantLevel++ {
		mWarn := cli.mark()
		// Step slightly off then directly onto the shrieker so HandlePlayerStepOnSculkShrieker fires.
		cli.sendMovePos(float64(shriekerX)+0.5, float64(shriekerY+1), float64(shriekerZ)+0.5, true)
		waitForBossCondition(t, 2*time.Second, fmt.Sprintf("shrieker warning level %d", wantLevel), func() bool {
			return sess.PlayerWarningLevel() >= wantLevel
		})

		// Verify shrieker shriek sound arrives over TCP.
		cli.waitForPacket(mWarn, 3*time.Second, fmt.Sprintf("PlaySound(shriek) warning %d", wantLevel), func(p protocol.Packet) bool {
			name, ok := decodeSoundName(p)
			return ok && name == server.SoundSculkShriekerShriek
		})

		// Advance 90 ticks so shrieker responds (Darkness + warning sound / Warden summon on level 4).
		for i := 0; i < server.SculkShriekerDurationTicks+2; i++ {
			h.srv.TickAllSculk()
			paceTicks(i)
		}

		// Verify Darkness effect (PlayUpdateMobEffect) over TCP.
		cli.waitForPacket(mWarn, 3*time.Second, fmt.Sprintf("PlayUpdateMobEffect(darkness) warning %d", wantLevel), func(p protocol.Packet) bool {
			if p.ID != protocol.PlayUpdateMobEffect {
				return false
			}
			eid, inst, _, err := server.DecodeUpdateMobEffectPacket(p.Body())
			return err == nil && eid == cli.entityID && inst.ID == server.EffectDarkness
		})

		if wantSound, ok := expectedWarnSounds[wantLevel]; ok {
			cli.waitForPacket(mWarn, 3*time.Second, fmt.Sprintf("PlaySound(%s)", wantSound), func(p protocol.Packet) bool {
				name, ok := decodeSoundName(p)
				return ok && name == wantSound
			})
			// Clear Darkness before simulating the 110-tick cooldown so the next shriek refreshes Darkness over TCP deterministically.
			h.srv.RemovePlayerEffect(sess, server.EffectDarkness)
			// Advance remaining player warning cooldown (200 - 90 = 110 ticks) so next warning can trigger.
			for i := 0; i < server.WardenWarningCooldownTicks-server.SculkShriekerDurationTicks+5; i++ {
				h.srv.TickAllSculk()
				paceTicks(i)
			}
		}
	}

	// Step 3: Verify Warden emerged (PlayAddEntity + Warden metadata PoseEmerging + emerge sound).
	wardens := h.srv.ActiveWardens()
	if len(wardens) != 1 {
		t.Fatalf("ActiveWardens count = %d, want 1", len(wardens))
	}
	wardenID := wardens[0].EntityID

	cli.waitForPacket(0, 3*time.Second, "PlayAddEntity(minecraft:warden)", func(p protocol.Packet) bool {
		ae, ok := decodeBossAddEntity(p)
		return ok && ae.EntityID == wardenID
	})
	cli.waitForPacket(0, 3*time.Second, "PlaySetEntityData(Warden PoseEmerging)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlaySetEntityData {
			return false
		}
		eid, pose, _, err := server.DecodeWardenEntityDataPacket(p.Body())
		return err == nil && eid == wardenID && pose == server.PoseEmerging
	})
	cli.waitForPacket(0, 3*time.Second, "PlaySound(entity.warden.emerge)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundWardenEmerge
	})

	// Finish the 134-tick emerging animation -> Warden stands up (PoseStanding).
	rng := rand.New(rand.NewSource(2612))
	mStand := cli.mark()
	for i := 0; i < server.WardenEmergingDurationTicks+2; i++ {
		h.srv.TickWardens(rng)
		paceTicks(i)
	}
	cli.waitForPacket(mStand, 3*time.Second, "PlaySetEntityData(Warden PoseStanding)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlaySetEntityData {
			return false
		}
		eid, pose, _, err := server.DecodeWardenEntityDataPacket(p.Body())
		return err == nil && eid == wardenID && pose == server.PoseStanding
	})

	// Step 4: Move player behind the solid stone wall (x=13.5, within 15-block Sonic Boom range),
	// provoke Warden anger so it roars & locks onto player, then fires Sonic Boom through the wall!
	// Place Warden at (7.5, surfaceY, 0.5) on the west side of the x=10 stone wall so distance=6 blocks.
	h.srv.Entities().Update(wardenID, func(e *world.Entity) {
		e.X, e.Y, e.Z = 7.5, float64(surfaceY), 0.5
	})
	// Keep WardenState coordinates aligned and trigger anger detection toward player behind wall.
	cli.sendMovePos(13.5, float64(surfaceY), 0.5, true)
	waitForBossCondition(t, 2*time.Second, "player moved behind stone wall", func() bool {
		return math.Abs(sess.Snapshot().X-13.5) < 0.5
	})
	h.srv.SetPlayerHealth(sess, 20.0, 20, 5.0)

	mSonic := cli.mark()
	// Add anger via vibration / detection (3 vibrations -> crosses >=80 anger -> Roar -> Chasing -> Sonic Boom).
	h.srv.AddWardenAnger(wardenID, cli.entityID, sess, 13.5, float64(surfaceY), 0.5, 90, true)

	// Tick through 84-tick Roar + Sonic Boom start + 34-tick charge -> Sonic Boom fires!
	for i := 0; i < server.WardenRoarDurationTicks+server.WardenSonicBoomTotalTicks+10; i++ {
		h.srv.TickWardens(rng)
		paceTicks(i)
		if sess.Snapshot().Health < 20.0 {
			break
		}
	}

	// Verify Sonic Boom wind-up + impact packets over TCP!
	cli.waitForPacket(mSonic, 3*time.Second, "PlayEntityEvent(Warden SonicBoom=62)", func(p protocol.Packet) bool {
		eid, status, ok := decodeEntityEventPacket(p)
		return ok && eid == wardenID && status == server.EntityEventWardenSonicBoom
	})
	cli.waitForPacket(mSonic, 3*time.Second, "PlaySound(entity.warden.sonic_charge)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundWardenSonicCharge
	})
	cli.waitForPacket(mSonic, 3*time.Second, "PlaySound(entity.warden.sonic_boom)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundWardenSonicBoom
	})
	cli.waitForPacket(mSonic, 3*time.Second, "PlayHurtAnimation(player)", func(p protocol.Packet) bool {
		eid, _, ok := decodeHurtAnimationPacket(p)
		return ok && eid == cli.entityID
	})
	cli.waitForPacket(mSonic, 3*time.Second, "PlaySetHealth(health <= 10.0 after Sonic Boom)", func(p protocol.Packet) bool {
		hp, _, _, ok := decodeSetHealthPacket(p)
		return ok && hp <= 10.5 && hp > 0
	})
	cli.waitForPacket(mSonic, 3*time.Second, "PlaySetEntityMotion(player knockback from Sonic Boom)", func(p protocol.Packet) bool {
		eid, vx, vy, vz, ok := decodeSetEntityMotion(p)
		return ok && eid == cli.entityID && (vx != 0 || vy != 0 || vz != 0)
	})

	// Verify beam particle ray calculation along Warden -> player trajectory.
	wSt, ok := h.srv.GetWardenState(wardenID)
	if !ok {
		t.Fatal("expected Warden state to remain active after Sonic Boom")
	}
	beamPts := server.ComputeWardenSonicBoomBeamPoints(wSt.X, wSt.Y, wSt.Z, 13.5, float64(surfaceY), 0.5)
	if len(beamPts) < 10 {
		t.Fatalf("expected Sonic Boom beam particle points >= 10, got %d", len(beamPts))
	}

	// Step 5: Player slays the Warden via TCP PlayAttackSB -> drops minecraft:sculk_catalyst!
	slot0 := world.HotbarContainerOffset
	sess.SetInventorySlot(slot0, world.NewNamedItemStack("minecraft:netherite_sword", 1))
	server.SetSlotItemMeta(sess, slot0, server.ItemMeta{
		Enchantments: map[string]int{"minecraft:sharpness": 5},
	})
	cli.sendSetCarriedItem(0)
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectResistance, 12000, 4))
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectStrength, 12000, 40))

	mKill := cli.mark()
	slayEntityOverTCP(t, h.srv, cli, sess, wardenID, float64(surfaceY))
	waitForBossCondition(t, 3*time.Second, "Warden slain", func() bool {
		_, alive := h.srv.GetWardenState(wardenID)
		return !alive && h.srv.Entities().Get(wardenID) == nil
	})

	cli.waitForPacket(mKill, 3*time.Second, "PlayDamageEvent(warden)", func(p protocol.Packet) bool {
		eid, ok := decodeDamageEventPacket(p)
		return ok && eid == wardenID
	})

	cli.waitForPacket(mKill, 3*time.Second, "PlaySound(entity.warden.death)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundWardenDeath
	})
	cli.waitForPacket(mKill, 3*time.Second, "PlayRemoveEntities(warden)", func(p protocol.Packet) bool {
		ids, ok := decodeRemoveEntities(p)
		if !ok {
			return false
		}
		for _, id := range ids {
			if id == wardenID {
				return true
			}
		}
		return false
	})

	catalystItemID := mustBossItemID(t, server.SculkCatalystItemID)
	cli.waitForPacket(mKill, 3*time.Second, "PlaySetEntityData(dropped sculk_catalyst)", func(p protocol.Packet) bool {
		_, itemID, cnt, ok := decodeItemEntityData(p)
		return ok && itemID == catalystItemID && cnt == 1
	})
	_ = dim
}

// =============================================================================
// 3. E2E Trial Chambers: Ominous Bottle -> Trial Omen -> Ominous Spawner -> Ominous Vault
// =============================================================================

func TestE2ETrialChambersOminousSpawnerAndVault2612(t *testing.T) {
	h := newBossEventHarness(t, 26124803, server.DifficultyNormal)
	h.srv.EnableTrialSpawnerEntityIntegration()
	surfaceY := world.FlatSurfaceY + 1
	dim := world.DimensionOverworld

	// Place a Trial Spawner at (6, surfaceY, 0) and an Ominous Vault at (12, surfaceY, 0).
	spX, spY, spZ := 6, surfaceY, 0
	vX, vY, vZ := 12, surfaceY, 0
	h.cache.SetBlock(spX, spY, spZ, server.MakeTrialSpawnerBlockState(server.TrialSpawnerStateWaitingForPlayers, false))
	_ = h.srv.EnsureTrialSpawnerAt(dim, spX, spY, spZ)
	h.srv.ConfigureTrialSpawnerAt(dim, spX, spY, spZ, "", "", server.MobTypeZombie)

	h.cache.SetBlock(vX, vY, vZ, server.MakeVaultBlockState(server.VaultStateInactive, "north", true))
	_ = h.srv.EnsureVaultAt(dim, vX, vY, vZ)

	cli, sess := h.connectPlayClient("TrialChampion", 2)
	if err := h.srv.SetPlayerGameMode(sess, server.GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}

	// Start 20 blocks away (> 14-block spawner range), drink Ominous Bottle -> Bad Omen.
	slot0 := world.HotbarContainerOffset
	slot1 := world.HotbarContainerOffset + 1
	sess.SetInventorySlot(slot0, world.NewNamedItemStack(server.ItemOminousBottle, 1))
	server.SetSlotOminousBottleAmplifier(sess, slot0, 0)
	sess.SetInventorySlot(slot1, world.NewNamedItemStack("minecraft:netherite_sword", 1))
	server.SetSlotItemMeta(sess, slot1, server.ItemMeta{
		Enchantments: map[string]int{"minecraft:sharpness": 5},
	})
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectResistance, 12000, 4))
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectStrength, 12000, 10))

	cli.sendMovePos(-18.5, float64(surfaceY), 0.5, true)
	waitForBossCondition(t, 2*time.Second, "player outside trial spawner range", func() bool {
		return math.Abs(sess.Snapshot().X-(-18.5)) < 0.5
	})

	mDrink := cli.mark()
	cli.sendSetCarriedItem(0)
	cli.sendUseItem(server.HandMain, 1)
	cli.waitForPacket(mDrink, 3*time.Second, "PlayUpdateMobEffect(minecraft:bad_omen)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayUpdateMobEffect {
			return false
		}
		eid, inst, _, err := server.DecodeUpdateMobEffectPacket(p.Body())
		return err == nil && eid == cli.entityID && inst.ID == server.EffectBadOmen
	})

	// Approach Trial Spawner -> Bad Omen converts to Trial Omen AND spawner turns Ominous!
	mOminous := cli.mark()
	cli.sendMovePos(3.5, float64(surfaceY), 0.5, true)
	waitForBossCondition(t, 2*time.Second, "player within trial spawner range", func() bool {
		return math.Abs(sess.Snapshot().X-3.5) < 0.5
	})
	h.srv.TickTrialSpawnersAndVaults()

	cli.waitForPacket(mOminous, 3*time.Second, "PlayRemoveMobEffect(minecraft:bad_omen)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayRemoveMobEffect {
			return false
		}
		eid, effID, err := server.DecodeRemoveMobEffectPacket(p.Body())
		return err == nil && eid == cli.entityID && effID == server.EffectBadOmen
	})
	cli.waitForPacket(mOminous, 3*time.Second, "PlayUpdateMobEffect(minecraft:trial_omen)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayUpdateMobEffect {
			return false
		}
		eid, inst, _, err := server.DecodeUpdateMobEffectPacket(p.Body())
		return err == nil && eid == cli.entityID && inst.ID == server.EffectTrialOmen
	})
	cli.waitForPacket(mOminous, 3*time.Second, "PlaySound(block.trial_spawner.ominous_activate)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundTrialSpawnerOminous
	})
	cli.waitForPacket(mOminous, 3*time.Second, "PlayBlockUpdate(trial_spawner ominous=true)", func(p protocol.Packet) bool {
		bx, by, bz, st, ok := decodeBlockUpdatePacket(p)
		if !ok || bx != spX || by != spY || bz != spZ {
			return false
		}
		_, ominous, isSpawner := server.ParseTrialSpawnerBlockState(st)
		return isSpawner && ominous
	})

	// Defeat all wave mobs spawned by the Ominous Trial Spawner via real TCP PlayAttackSB!
	cli.sendSetCarriedItem(1)
	waitForBossCondition(t, 2*time.Second, "player selects sword slot 1", func() bool {
		return sess.SelectedSlot() == 1
	})
	defeatedMobs := 0
	// Record mReward before slaying so background 20 TPS ticks advancing straight
	// to cooldown under -race cannot emit reward packets before the mark.
	// Search PlayAddEntity(trial mob) from mOminous because the first mob may have
	// already spawned while awaiting PlayBlockUpdate(ominous=true).
	mReward := cli.mark()
	for round := 0; round < 20; round++ {
		// Tick until either a mob is active or the spawner transitions to reward/cooldown.
		var spSnap *server.TrialSpawnerBlockEntity
		for tick := 0; tick < server.TrialSpawnerDefaultSpawnInterval+5; tick++ {
			h.srv.TickTrialSpawnersAndVaults()
			spSnap = h.srv.EnsureTrialSpawnerAt(dim, spX, spY, spZ)
			if spSnap == nil {
				t.Fatal("trial spawner disappeared")
			}
			if len(spSnap.CurrentMobs) > 0 ||
				spSnap.State == server.TrialSpawnerStateWaitingForRewardEjection ||
				spSnap.State == server.TrialSpawnerStateCooldown {
				break
			}
		}
		if spSnap.State == server.TrialSpawnerStateWaitingForRewardEjection ||
			spSnap.State == server.TrialSpawnerStateCooldown {
			break
		}
		if len(spSnap.CurrentMobs) == 0 {
			t.Fatalf("expected active trial spawner mobs or reward state, got %+v", spSnap)
		}
		for _, mobID := range spSnap.CurrentMobs {
			if defeatedMobs == 0 {
				cli.waitForPacket(mOminous, 3*time.Second, fmt.Sprintf("PlayAddEntity(trial mob %d)", mobID), func(p protocol.Packet) bool {
					ae, ok := decodeBossAddEntity(p)
					return ok && ae.EntityID == mobID
				})
			}
			slayEntityOverTCP(t, h.srv, cli, sess, mobID, float64(surfaceY))
			defeatedMobs++
		}
	}
	if defeatedMobs < int(server.TrialSpawnerDefaultTotalMobs) {
		t.Fatalf("defeated %d trial mobs, want >= %d", defeatedMobs, int(server.TrialSpawnerDefaultTotalMobs))
	}

	// Advance reward delay (40 ticks) -> spawner ejects Ominous Trial Key!
	for i := 0; i < server.TrialSpawnerRewardDelayTicks+5; i++ {
		h.srv.TickTrialSpawnersAndVaults()
		st, _, _ := server.ParseTrialSpawnerBlockState(h.cache.GetBlock(spX, spY, spZ))
		if st == server.TrialSpawnerStateCooldown {
			break
		}
	}
	ominousKeyItemID := mustBossItemID(t, server.ItemOminousTrialKey)
	cli.waitForPacket(mReward, 3*time.Second, "PlaySound(block.trial_spawner.eject_item)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundTrialSpawnerEjectItem
	})
	keyMetaPkt := cli.waitForPacket(mReward, 3*time.Second, "PlaySetEntityData(dropped ominous_trial_key)", func(p protocol.Packet) bool {
		_, itemID, cnt, ok := decodeItemEntityData(p)
		return ok && itemID == ominousKeyItemID && cnt >= 1
	})
	keyEntityID, _, _, _ := decodeItemEntityData(keyMetaPkt)
	cli.waitForPacket(mReward, 3*time.Second, "PlayAddEntity(dropped ominous_trial_key)", func(p protocol.Packet) bool {
		ae, ok := decodeBossAddEntity(p)
		return ok && ae.EntityID == keyEntityID
	})

	// Move player onto the spawner to pick up the dropped Ominous Trial Key via TCP PlayMovePos!
	cli.sendMovePos(float64(spX)+0.5, float64(spY)+1.0, float64(spZ)+0.5, true)
	keyHotbarIdx := -1
	waitForBossCondition(t, 3*time.Second, "player picked up ominous_trial_key", func() bool {
		for i := 0; i < 9; i++ {
			st := sess.InventorySlot(world.HotbarContainerOffset + i)
			if !st.IsEmpty() && st.ResolvedID() == server.ItemOminousTrialKey {
				keyHotbarIdx = i
				return true
			}
		}
		return false
	})

	// Approach the Ominous Vault -> transitions inactive -> active!
	cli.sendMovePos(float64(vX)-1.5, float64(vY), float64(vZ)+0.5, true)
	waitForBossCondition(t, 2*time.Second, "player near ominous vault", func() bool {
		return math.Abs(sess.Snapshot().X-(float64(vX)-1.5)) < 0.5
	})
	h.srv.TickTrialSpawnersAndVaults()
	cli.waitForPacket(0, 3*time.Second, "PlayBlockUpdate(vault active)", func(p protocol.Packet) bool {
		bx, by, bz, st, ok := decodeBlockUpdatePacket(p)
		if !ok || bx != vX || by != vY || bz != vZ {
			return false
		}
		vs, _, ominous, isVault := server.ParseVaultBlockState(st)
		return isVault && ominous && vs == server.VaultStateActive
	})

	// Right-click Ominous Vault via TCP PlayUseItemOn holding Ominous Trial Key -> unlocks & ejects loot!
	mUnlock := cli.mark()
	cli.sendSetCarriedItem(int16(keyHotbarIdx))
	cli.sendUseItemOn(server.HandMain, vX, vY, vZ, 4, 10)

	cli.waitForPacket(mUnlock, 3*time.Second, "PlayBlockUpdate(vault unlocking)", func(p protocol.Packet) bool {
		bx, by, bz, st, ok := decodeBlockUpdatePacket(p)
		if !ok || bx != vX || by != vY || bz != vZ {
			return false
		}
		vs, _, ominous, isVault := server.ParseVaultBlockState(st)
		return isVault && ominous && vs == server.VaultStateUnlocking
	})
	cli.waitForPacket(mUnlock, 3*time.Second, "PlaySound(block.vault.insert_item)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundVaultInsertItem
	})

	// Advance through unlocking (14 ticks) & loot ejection -> verify ejected item drop packets over TCP!
	for i := 0; i < server.VaultUnlockingDurationTicks+160; i++ {
		h.srv.TickTrialSpawnersAndVaults()
		vs, _, _, _ := server.ParseVaultBlockState(h.cache.GetBlock(vX, vY, vZ))
		if vs == server.VaultStateInactive {
			break
		}
	}
	cli.waitForPacket(mUnlock, 3*time.Second, "PlaySound(block.vault.eject_item)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundVaultEjectItem
	})
	cli.waitForPacket(mUnlock, 3*time.Second, "PlaySetEntityData(vault ejected loot item)", func(p protocol.Packet) bool {
		_, itemID, cnt, ok := decodeItemEntityData(p)
		return ok && itemID >= 0 && cnt >= 1
	})
	cli.waitForPacket(mUnlock, 3*time.Second, "PlayBlockUpdate(vault inactive after ejection)", func(p protocol.Packet) bool {
		bx, by, bz, st, ok := decodeBlockUpdatePacket(p)
		if !ok || bx != vX || by != vY || bz != vZ {
			return false
		}
		vs, _, _, isVault := server.ParseVaultBlockState(st)
		return isVault && vs == server.VaultStateInactive
	})
	if !h.srv.HasPlayerUnlockedVault(dim, vX, vY, vZ, sess) {
		t.Fatal("expected HasPlayerUnlockedVault to be true for player after unlock")
	}

	// Give the SAME player a second Ominous Trial Key and attempt repeat unlock -> MUST be rejected!
	sess.SetInventorySlot(world.HotbarContainerOffset+keyHotbarIdx, world.NewNamedItemStack(server.ItemOminousTrialKey, 1))
	mRepeat := cli.mark()
	cli.sendUseItemOn(server.HandMain, vX, vY, vZ, 4, 11)
	cli.waitForPacket(mRepeat, 3*time.Second, "PlaySound(block.vault.insert_item_fail) on repeat unlock", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == server.SoundVaultInsertItemFail
	})
	if got := sess.InventorySlot(world.HotbarContainerOffset + keyHotbarIdx).Count; got != 1 {
		t.Fatalf("repeat unlock consumed key: remaining count = %d, want 1", got)
	}
	vs, _, _, _ := server.ParseVaultBlockState(h.cache.GetBlock(vX, vY, vZ))
	if vs != server.VaultStateInactive {
		t.Fatalf("vault state after rejected repeat unlock = %q, want inactive", vs)
	}
}

// =============================================================================
// 4. E2E Wither: T-Shape + 3rd Skull via PlayUseItemOn -> Boss Bar -> Explosion -> Nether Star
// =============================================================================

func TestE2EWitherSummonBattleAndNetherStar2612(t *testing.T) {
	h := newBossEventHarness(t, 26124804, server.DifficultyNormal)
	surfaceY := world.FlatSurfaceY + 1

	// Lay an obsidian blast-resistant arena floor under the summoning site (with
	// two breakable stone witness blocks adjacent to the T-shape) so the Wither's
	// radius-7 spawn explosion visibly breaks blocks and emits explosion packets
	// without flooding the 256-packet TCP outbound queue with hundreds of flat-world
	// dirt updates in a single tick.
	obsidian := mustNamedBlockState(t, "minecraft:obsidian")
	for x := -3; x <= 13; x++ {
		for z := -3; z <= 13; z++ {
			h.cache.SetBlock(x, surfaceY-1, z, obsidian)
			h.cache.SetBlock(x, surfaceY-2, z, obsidian)
		}
	}
	h.cache.SetBlock(3, surfaceY, 5, world.StateStone)
	h.cache.SetBlock(7, surfaceY, 5, world.StateStone)

	cli, sess := h.connectPlayClient("WitherSlayer", 2)
	if err := h.srv.SetPlayerGameMode(sess, server.GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}

	// Position player within survival placement reach of (5, surfaceY..surfaceY+2, 5).
	cli.sendMovePos(5.5, float64(surfaceY), 2.5, true)
	waitForBossCondition(t, 2*time.Second, "player positioned at build site", func() bool {
		return math.Abs(sess.Snapshot().X-5.5) < 0.5 && math.Abs(sess.Snapshot().Z-2.5) < 0.5
	})

	// Equip hotbar:
	// slot 0: 4x minecraft:soul_sand
	// slot 1: 3x minecraft:wither_skeleton_skull
	// slot 2: Sharpness V minecraft:netherite_sword
	slot0 := world.HotbarContainerOffset
	slot1 := world.HotbarContainerOffset + 1
	slot2 := world.HotbarContainerOffset + 2
	sess.SetInventorySlot(slot0, world.NewNamedItemStack(server.SoulSandBlockID, 4))
	sess.SetInventorySlot(slot1, world.NewNamedItemStack(server.WitherSkeletonSkullBlockID, 3))
	sess.SetInventorySlot(slot2, world.NewNamedItemStack("minecraft:netherite_sword", 1))
	server.SetSlotItemMeta(sess, slot2, server.ItemMeta{
		Enchantments: map[string]int{"minecraft:sharpness": 5},
	})
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectResistance, 12000, 3))
	h.srv.ApplyPlayerEffect(sess, server.NewStatusEffectInstance(server.EffectStrength, 12000, 30))

	// Place Soul Sand T-shape via real TCP PlayUseItemOn:
	// stem (5, surfaceY, 5), center (5, surfaceY+1, 5), west arm (4, surfaceY+1, 5), east arm (6, surfaceY+1, 5).
	cli.sendSetCarriedItem(0)
	var seq int32 = 1
	placeAndWait := func(clickX, clickY, clickZ int, face int32, targetX, targetY, targetZ int, wantBlock string) {
		t.Helper()
		cli.sendUseItemOn(server.HandMain, clickX, clickY, clickZ, face, seq)
		seq++
		waitForBossCondition(t, 2*time.Second, fmt.Sprintf("placed %s at (%d,%d,%d)", wantBlock, targetX, targetY, targetZ), func() bool {
			return world.BlockName(h.cache.GetBlock(targetX, targetY, targetZ)) == wantBlock
		})
	}
	placeAndWait(5, surfaceY-1, 5, 1, 5, surfaceY, 5, server.SoulSandBlockID)
	placeAndWait(5, surfaceY, 5, 1, 5, surfaceY+1, 5, server.SoulSandBlockID)
	placeAndWait(5, surfaceY+1, 5, 4, 4, surfaceY+1, 5, server.SoulSandBlockID)
	placeAndWait(5, surfaceY+1, 5, 5, 6, surfaceY+1, 5, server.SoulSandBlockID)

	// Switch to Wither Skeleton Skulls and place skulls 1, 2, and 3 via real TCP PlayUseItemOn!
	cli.sendSetCarriedItem(1)
	placeAndWait(4, surfaceY+1, 5, 1, 4, surfaceY+2, 5, server.WitherSkeletonSkullBlockID)
	placeAndWait(5, surfaceY+1, 5, 1, 5, surfaceY+2, 5, server.WitherSkeletonSkullBlockID)

	// Placing the 3rd skull completes the T-shape and summons the Wither!
	mSummon := cli.mark()
	cli.sendUseItemOn(server.HandMain, 6, surfaceY+1, 5, 1, seq)
	seq++

	// Wait for Wither boss bar ADD packet (purple, DarkenScreen=true, "entity.minecraft.wither") over TCP.
	addBarPkt := cli.waitForPacket(mSummon, 3*time.Second, "PlayBossEvent ADD (Wither)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayBossEvent {
			return false
		}
		ev, err := server.DecodeBossEventPacket(p.Body())
		return err == nil &&
			ev.Operation == server.BossEventOpAdd &&
			ev.Color == server.BossBarColorPurple &&
			(ev.Flags&server.BossBarFlagDarkenScreen) != 0 &&
			(ev.Name.Translate == "entity.minecraft.wither" || strings.Contains(ev.Name.PlainText(), "Wither"))
	})
	addBarEv, err := server.DecodeBossEventPacket(addBarPkt.Body())
	if err != nil {
		t.Fatalf("DecodeBossEventPacket(Wither ADD): %v", err)
	}
	witherBarUUID := addBarEv.UUID

	// Verify PlayAddEntity arrived over TCP for the summoned Wither.
	var witherID int32
	addWitherPkt := cli.waitForPacket(mSummon, 3*time.Second, "PlayAddEntity(minecraft:wither)", func(p protocol.Packet) bool {
		ae, ok := decodeBossAddEntity(p)
		if !ok {
			return false
		}
		ent := h.srv.Entities().Get(ae.EntityID)
		return ent != nil && ent.TypeName == server.MobTypeWither
	})
	aeWither, _ := decodeBossAddEntity(addWitherPkt)
	witherID = aeWither.EntityID

	// Verify all 7 pattern blocks were consumed to air.
	for _, pos := range [][3]int{
		{5, surfaceY, 5},
		{4, surfaceY + 1, 5}, {5, surfaceY + 1, 5}, {6, surfaceY + 1, 5},
		{4, surfaceY + 2, 5}, {5, surfaceY + 2, 5}, {6, surfaceY + 2, 5},
	} {
		if got := h.cache.GetBlock(pos[0], pos[1], pos[2]); got != world.StateAir {
			t.Fatalf("expected pattern block %v to be cleared to air, got %s", pos, world.BlockName(got))
		}
	}

	// Verify invulnerability while charging: TCP PlayAttackSB deals 0 damage.
	cli.sendSetCarriedItem(2)
	stBefore, ok := h.srv.GetWitherState(witherID)
	if !ok || stBefore.InvulnerableTicks <= 0 {
		t.Fatalf("expected Wither charging state, got ok=%v st=%+v", ok, stBefore)
	}
	cli.sendAttack(witherID)
	time.Sleep(25 * time.Millisecond)
	stCheck, _ := h.srv.GetWitherState(witherID)
	if stCheck.Health < stBefore.Health {
		t.Fatalf("Wither took damage while invulnerable: before=%.1f after=%.1f", stBefore.Health, stCheck.Health)
	}

	// Advance the 220-tick invulnerability countdown -> Wither reaches 300 HP & explodes!
	rng := rand.New(rand.NewSource(261204))
	mExplode := cli.mark()
	for i := 0; i < int(server.WitherInvulnerableTicks)+5; i++ {
		h.srv.TickWithers(rng)
		paceTicks(i)
		if st, ok := h.srv.GetWitherState(witherID); ok && st.InvulnerableTicks == 0 {
			break
		}
	}
	stReady, ok := h.srv.GetWitherState(witherID)
	if !ok || stReady.InvulnerableTicks != 0 || stReady.Phase() != server.WitherPhaseAerial {
		t.Fatalf("expected Wither Aerial phase after charge, got ok=%v inv=%d phase=%v", ok, stReady.InvulnerableTicks, stReady.Phase())
	}
	cli.waitForPacket(mExplode, 3*time.Second, "PlaySound(entity.wither.spawn)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == "minecraft:entity.wither.spawn"
	})
	cli.waitForPacket(mExplode, 3*time.Second, "PlaySound(entity.generic.explode)", func(p protocol.Packet) bool {
		name, ok := decodeSoundName(p)
		return ok && name == "minecraft:entity.generic.explode"
	})
	cli.waitForPacket(mExplode, 3*time.Second, "PlayLevelEvent(explosion particles)", func(p protocol.Packet) bool {
		return p.ID == protocol.PlayLevelEvent
	})
	cli.waitForPacket(mExplode, 3*time.Second, "PlayBossEvent UPDATE_PROGRESS (Wither full HP)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayBossEvent {
			return false
		}
		ev, err := server.DecodeBossEventPacket(p.Body())
		return err == nil && ev.UUID == witherBarUUID && ev.Operation == server.BossEventOpUpdateProgress && ev.Progress >= 0.99
	})
	if h.cache.GetBlock(3, surfaceY, 5) != world.StateAir || h.cache.GetBlock(7, surfaceY, 5) != world.StateAir {
		t.Fatal("expected Wither spawn explosion to destroy adjacent stone witness blocks")
	}

	// Fight & defeat Wither via real TCP PlayAttackSB -> verify Nether Star drop and boss bar removal!
	mBattle := cli.mark()
	slayEntityOverTCP(t, h.srv, cli, sess, witherID, float64(surfaceY))
	waitForBossCondition(t, 3*time.Second, "Wither defeated", func() bool {
		_, alive := h.srv.GetWitherState(witherID)
		return !alive && h.srv.Entities().Get(witherID) == nil
	})

	// Verify Wither Boss Bar REMOVE packet over TCP.
	cli.waitForPacket(mBattle, 3*time.Second, "PlayBossEvent REMOVE (Wither)", func(p protocol.Packet) bool {
		if p.ID != protocol.PlayBossEvent {
			return false
		}
		ev, err := server.DecodeBossEventPacket(p.Body())
		return err == nil && ev.UUID == witherBarUUID && ev.Operation == server.BossEventOpRemove
	})

	// Verify Wither entity removal over TCP.
	cli.waitForPacket(mBattle, 3*time.Second, "PlayRemoveEntities(wither)", func(p protocol.Packet) bool {
		ids, ok := decodeRemoveEntities(p)
		if !ok {
			return false
		}
		for _, id := range ids {
			if id == witherID {
				return true
			}
		}
		return false
	})

	// Verify Nether Star (minecraft:nether_star) item drop over TCP!
	netherStarItemID := mustBossItemID(t, server.NetherStarItemID)
	starMetaPkt := cli.waitForPacket(mBattle, 3*time.Second, "PlaySetEntityData(dropped nether_star)", func(p protocol.Packet) bool {
		_, itemID, cnt, ok := decodeItemEntityData(p)
		return ok && itemID == netherStarItemID && cnt == 1
	})
	starEntID, _, _, _ := decodeItemEntityData(starMetaPkt)
	cli.waitForPacket(mBattle, 3*time.Second, "PlayAddEntity(dropped nether_star)", func(p protocol.Packet) bool {
		ae, ok := decodeBossAddEntity(p)
		return ok && ae.EntityID == starEntID
	})

	if _, hasBar := h.srv.GetEntityBossBar(witherID); hasBar {
		t.Fatal("expected Wither boss bar to be removed from server after death")
	}
}
