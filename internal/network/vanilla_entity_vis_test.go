package network

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func newEntityVisTestHandler(t *testing.T) (*handler, *Conn, *server.Server) {
	t.Helper()
	srvConn, cliConn := net.Pipe()
	t.Cleanup(func() {
		_ = srvConn.Close()
		_ = cliConn.Close()
	})

	chunks := world.NewCache(-1, world.GenerateFlat)
	cfg := server.DefaultConfig()
	srv, err := server.NewWithCache(cfg, chunks)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sConn := NewConn(srvConn)
	sConn.SetState(protocol.StatePlay)
	sConn.Profile = server.Profile{Name: "Viewer", UUID: [16]byte{0x42, 0x01}}
	cConn := NewConn(cliConn)
	cConn.SetState(protocol.StatePlay)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	session, err := srv.RegisterPlayerPending(sConn.Profile, sConn.Enqueue)
	if err != nil {
		t.Fatalf("RegisterPlayerPending: %v", err)
	}
	session.SetJoined(true)
	srv.SetPlayerTransform(session, 8.5, 65.0, 8.5, 0, 0, true)
	srv.SetPlayerViewDistance(session, 4)

	h := &handler{
		conn:    sConn,
		srv:     srv,
		session: session,
		log:     logger,
		ctx:     ctx,
	}
	for i := range h.hotbar {
		h.hotbar[i] = -1
	}
	return h, cConn, srv
}

func drainEntityVisPackets(t *testing.T, c *Conn, wait time.Duration) []protocol.Packet {
	t.Helper()
	var out []protocol.Packet
	deadline := time.Now().Add(wait)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		if err := c.raw.SetReadDeadline(time.Now().Add(rem)); err != nil {
			break
		}
		pkt, err := protocol.ReadPacket(c.br, c.compressionThreshold)
		if err != nil {
			break
		}
		out = append(out, pkt)
	}
	_ = c.raw.SetReadDeadline(time.Time{})
	return out
}

func decodeAddEntityDataField(t *testing.T, body *protocol.Reader) (entityID int32, typeID int32, data int32) {
	t.Helper()
	var err error
	if entityID, err = body.VarInt(); err != nil {
		t.Fatalf("AddEntity entityID: %v", err)
	}
	if _, err = body.UUID(); err != nil {
		t.Fatalf("AddEntity uuid: %v", err)
	}
	if typeID, err = body.VarInt(); err != nil {
		t.Fatalf("AddEntity typeID: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err = body.Float64(); err != nil {
			t.Fatalf("AddEntity pos[%d]: %v", i, err)
		}
	}
	if _, _, _, err = body.LPVec3(); err != nil {
		t.Fatalf("AddEntity lpvec3: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err = body.ReadByte(); err != nil {
			t.Fatalf("AddEntity rot[%d]: %v", i, err)
		}
	}
	if data, err = body.VarInt(); err != nil {
		t.Fatalf("AddEntity data: %v", err)
	}
	return entityID, typeID, data
}

func decodeEquipmentSlots(t *testing.T, body *protocol.Reader) (entityID int32, slots map[byte]int32) {
	t.Helper()
	var err error
	if entityID, err = body.VarInt(); err != nil {
		t.Fatalf("SetEquipment entityID: %v", err)
	}
	slots = make(map[byte]int32)
	for {
		hdr, err := body.ReadByte()
		if err != nil {
			t.Fatalf("SetEquipment slot header: %v", err)
		}
		slot := hdr & 0x7F
		count, err := body.VarInt()
		if err != nil {
			t.Fatalf("SetEquipment count: %v", err)
		}
		var itemID int32
		if count > 0 {
			if itemID, err = body.VarInt(); err != nil {
				t.Fatalf("SetEquipment itemID: %v", err)
			}
			// Added/removed component counts (0, 0).
			if _, err = body.VarInt(); err != nil {
				t.Fatalf("SetEquipment added: %v", err)
			}
			if _, err = body.VarInt(); err != nil {
				t.Fatalf("SetEquipment removed: %v", err)
			}
		}
		slots[slot] = itemID
		if hdr&0x80 == 0 {
			break
		}
	}
	return entityID, slots
}

func TestEntitySpawnVisibilityMetadataEquipmentAndAddDataWire(t *testing.T) {
	h, cli, srv := newEntityVisTestHandler(t)
	dim := world.DimensionOverworld

	// Spawn diverse mobs & projectiles before syncVisibleEntities.
	sheepID, err := srv.SpawnBabyMob(dim, 9.5, 65, 9.5, server.MobTypeSheep)
	if err != nil {
		t.Fatalf("SpawnBabyMob(sheep): %v", err)
	}
	srv.SetSheepColor(sheepID, 11) // blue
	srv.SetSheepSheared(sheepID, true)
	srv.SetEntityFireTicks(sheepID, 80)
	srv.SetMobCustomName2612(sheepID, "Woolly")

	skelID, err := srv.SpawnMobInDimension(dim, 10.5, 65, 9.5, server.MobTypeSkeleton)
	if err != nil {
		t.Fatalf("SpawnMobInDimension(skeleton): %v", err)
	}
	srv.SetUndeadEquipment(
		skelID,
		world.NewNamedItemStack("minecraft:bow", 1),
		world.ItemStack{},
		world.NewNamedItemStack("minecraft:iron_helmet", 1),
	)

	creeperID, err := srv.SpawnMobInDimension(dim, 11.5, 65, 9.5, server.MobTypeCreeper)
	if err != nil {
		t.Fatalf("SpawnMobInDimension(creeper): %v", err)
	}
	srv.SetCreeperCharged(creeperID, true)

	golemID, err := srv.SpawnIronGolem(dim, 12.5, 65, 9.5, true)
	if err != nil {
		t.Fatalf("SpawnIronGolem: %v", err)
	}
	srv.SetMobHealth(golemID, 45.0)

	// Wind charge projectile with explicit shooter EntityID = 999.
	wcID, err := srv.SpawnWindCharge(dim, 8.5, 67, 8.5, 0.2, 0, 0, 999, false)
	if err != nil {
		t.Fatalf("SpawnWindChargeProjectile: %v", err)
	}

	// Falling block entity with sand block state ID.
	sandState, ok := world.DefaultBlockStateID("minecraft:sand")
	if !ok || sandState == 0 {
		t.Fatal("missing sand block state")
	}
	srv.Chunks().SpawnFallingBlockEntity(world.FallingBlockEntitySnapshot{
		X: 7.5, Y: 70.0, Z: 7.5, BlockState: sandState, DropItem: true,
	})
	fbID := srv.Entities().Add(&world.Entity{
		TypeID:    server.ResolveEntityTypeID(world.FallingEntityTypeName),
		TypeName:  world.FallingEntityTypeName,
		Dimension: dim,
		X:         7.5, Y: 70.0, Z: 7.5,
	})

	// Run syncVisibleEntities concurrently while draining packets from the client pipe.
	done := make(chan error, 1)
	go func() {
		done <- h.syncVisibleEntities()
	}()
	pkts := drainEntityVisPackets(t, cli, 250*time.Millisecond)
	if err := <-done; err != nil {
		t.Fatalf("syncVisibleEntities: %v", err)
	}

	addDataByID := make(map[int32]int32)
	metaCountByID := make(map[int32]int)
	equipByID := make(map[int32]map[byte]int32)
	sawGolemCrackHP := false

	for _, p := range pkts {
		switch p.ID {
		case protocol.PlayAddEntity:
			id, _, data := decodeAddEntityDataField(t, p.Body())
			addDataByID[id] = data
		case protocol.PlaySetEntityData:
			r := p.Body()
			id, err := r.VarInt()
			if err != nil {
				t.Fatalf("SetEntityData entityID: %v", err)
			}
			metaCountByID[id]++
			if id == golemID {
				// Check if this packet carries LivingEntity health = 45.0.
				idx, _ := r.ReadByte()
				ser, _ := r.VarInt()
				if idx == server.EntityDataLivingHealthID && ser == server.EntityDataSerializerFloat {
					if hp, err := r.Float32(); err == nil && hp == 45.0 {
						sawGolemCrackHP = true
					}
				}
			}
		case protocol.PlaySetEquipment:
			id, slots := decodeEquipmentSlots(t, p.Body())
			equipByID[id] = slots
		}
	}

	if got := addDataByID[wcID]; got != 999 {
		t.Fatalf("PlayAddEntity Data for wind_charge = %d, want shooter 999", got)
	}
	if got := addDataByID[fbID]; got != int32(sandState) {
		t.Fatalf("PlayAddEntity Data for falling_block = %d, want sand state %d", got, sandState)
	}
	if metaCountByID[sheepID] < 3 {
		t.Fatalf("expected >=3 PlaySetEntityData packets (base+wool+baby) for sheep, got %d", metaCountByID[sheepID])
	}
	if metaCountByID[creeperID] < 1 {
		t.Fatalf("expected PlaySetEntityData for charged creeper, got %d", metaCountByID[creeperID])
	}
	if !sawGolemCrackHP {
		t.Fatal("expected Iron Golem spawn metadata to include LivingEntity health (45.0) for crackiness")
	}

	bowID, _ := world.ItemNameToID("minecraft:bow")
	helmID, _ := world.ItemNameToID("minecraft:iron_helmet")
	skelSlots := equipByID[skelID]
	if skelSlots == nil || skelSlots[byte(server.EquipmentSlotMainHand)] != bowID || skelSlots[byte(server.EquipmentSlotHead)] != helmID {
		t.Fatalf("skeleton PlaySetEquipment slots = %+v, want mainhand=%d head=%d", skelSlots, bowID, helmID)
	}
}

func TestChunkStreamTriggersHydrateLoadedChunk(t *testing.T) {
	h, cli, srv := newEntityVisTestHandler(t)
	dim := world.DimensionOverworld
	cache := srv.Chunks()

	// Preload chunk (0, 0) and attach a structure shulker + elytra item frame + mob spawner.
	stone, _ := world.DefaultBlockStateID("minecraft:stone")
	spawnerSt, _ := world.DefaultBlockStateID("minecraft:spawner")
	cache.SetBlock(5, 66, 4, stone)
	cache.SetBlock(6, 65, 6, spawnerSt)
	ch := cache.LoadedChunk(0, 0)
	if ch == nil {
		t.Fatal("expected chunk (0,0) resident")
	}
	ch.AddStructureBlockEntity(world.StructureBlockEntity{
		ID: "minecraft:mob_spawner", X: 6, Y: 65, Z: 6, SpawnerEntityID: "minecraft:skeleton",
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:shulker", X: 3.5, Y: 65, Z: 3.5, BlockX: 3, BlockY: 65, BlockZ: 3, PersistenceRequired: true,
	})
	ch.AddStructureEntity(world.StructureEntity{
		ID: "minecraft:item_frame", X: 5.5, Y: 66.5, Z: 5.5, BlockX: 5, BlockY: 66, BlockZ: 5,
		Rotation: 0, Item: "minecraft:elytra", PersistenceRequired: true,
	})

	st := newStreamer(cache, h.conn, h.log, 2)
	st.onChunkSent = func(cx, cz int32) {
		var loaded *world.Chunk
		if c := srv.DimensionChunks(dim); c != nil {
			loaded = c.LoadedChunk(cx, cz)
		}
		srv.HydrateLoadedChunk(dim, cx, cz, loaded)
		srv.SendChunkBlockEntityPackets(h.session, dim, cx, cz)
	}

	// Drain client pipe in background while streaming chunk (0, 0).
	drainDone := make(chan struct{})
	go func() {
		_ = drainEntityVisPackets(t, cli, 250*time.Millisecond)
		close(drainDone)
	}()

	st.parallelSend(h.ctx, [][2]int32{{0, 0}})
	<-drainDone

	if !srv.IsChunkHydrated(dim, 0, 0) {
		t.Fatal("expected chunk (0, 0) to be marked hydrated after streamer sent it")
	}
	sawShulker := false
	sawElytraFrame := false
	for _, e := range srv.Entities().All() {
		switch e.TypeName {
		case server.MobTypeShulker:
			sawShulker = true
		case server.EntityTypeItemFrame:
			if fst, ok := srv.ItemFrameState(e.ID); ok && fst.Item.ResolvedID() == "minecraft:elytra" {
				sawElytraFrame = true
			}
		}
	}
	if !sawShulker || !sawElytraFrame {
		t.Fatalf("expected shulker (%v) and elytra item_frame (%v) spawned on chunk stream", sawShulker, sawElytraFrame)
	}
}

func TestOffHandUseItemOnCallsInteractBlockWithHand(t *testing.T) {
	h, cli, srv := newEntityVisTestHandler(t)
	srv.SetPlayerGameMode(h.session, server.GameModeSurvival)
	cache := srv.Chunks()

	// Place an empty flower_pot at (8, 65, 9) and an uncharged respawn_anchor at (9, 65, 9).
	potState, ok := world.DefaultBlockStateID("minecraft:flower_pot")
	if !ok {
		t.Fatal("missing flower_pot state")
	}
	anchorState, ok := world.DefaultBlockStateID("minecraft:respawn_anchor")
	if !ok {
		t.Fatal("missing respawn_anchor state")
	}
	cache.SetBlock(8, 65, 9, potState)
	cache.SetBlock(9, 65, 9, anchorState)

	// Main hand is EMPTY; put poppy in off-hand (slot 45) and send PlayUseItemOn(hand=1).
	h.session.SetInventorySlot(server.OffHandContainerSlot, world.NewNamedItemStack("minecraft:poppy", 2))

	buildUseItemOn := func(hand, x, y, z, face, seq int32) protocol.Packet {
		w := protocol.NewWriter(32)
		w.VarInt(hand)
		w.Position(int(x), int(y), int(z))
		w.VarInt(face)
		w.Float32(0.5).Float32(0.5).Float32(0.5)
		w.Bool(false) // insideBlock
		w.Bool(false) // worldBorderHit
		w.VarInt(seq)
		return protocol.Packet{ID: protocol.PlayUseItemOn, Data: w.Bytes()}
	}

	// Drain client responses asynchronously so net.Pipe writes never block.
	drainCh := make(chan []protocol.Packet, 1)
	go func() {
		drainCh <- drainEntityVisPackets(t, cli, 200*time.Millisecond)
	}()

	if err := h.handleUseItemOn(buildUseItemOn(server.HandOffHand, 8, 65, 9, 1, 11)); err != nil {
		t.Fatalf("handleUseItemOn(flower_pot, offhand): %v", err)
	}
	if got := world.BlockName(cache.GetBlock(8, 65, 9)); got != "minecraft:potted_poppy" {
		t.Fatalf("flower_pot after off-hand poppy = %q, want minecraft:potted_poppy", got)
	}
	if rem := h.session.InventorySlot(server.OffHandContainerSlot); rem.Count != 1 {
		t.Fatalf("off-hand poppy count = %d, want 1", rem.Count)
	}

	// Now put glowstone in off-hand and charge the respawn_anchor via off-hand UseItemOn!
	h.session.SetInventorySlot(server.OffHandContainerSlot, world.NewNamedItemStack("minecraft:glowstone", 3))
	if err := h.handleUseItemOn(buildUseItemOn(server.HandOffHand, 9, 65, 9, 1, 12)); err != nil {
		t.Fatalf("handleUseItemOn(respawn_anchor, offhand): %v", err)
	}
	if charges := world.BlockProperties(cache.GetBlock(9, 65, 9))["charges"]; charges != "1" {
		t.Fatalf("respawn_anchor charges after off-hand glowstone = %q, want \"1\"", charges)
	}
	if rem := h.session.InventorySlot(server.OffHandContainerSlot); rem.Count != 2 {
		t.Fatalf("off-hand glowstone count = %d, want 2", rem.Count)
	}

	pkts := <-drainCh
	acks := 0
	for _, p := range pkts {
		if p.ID == protocol.PlayBlockChangedAck {
			acks++
		}
	}
	if acks < 2 {
		t.Fatalf("expected >=2 PlayBlockChangedAck packets, got %d", acks)
	}
}
