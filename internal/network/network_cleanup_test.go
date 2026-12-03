package network

import (
	"io"
	"log/slog"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestSyncHeldHandSlotAndSyncInventorySlot(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatal(err)
	}

	raw := &recordingConn{}
	conn := NewConn(raw)
	defer conn.Close()

	sess, err := srv.RegisterPlayer(server.Profile{Name: "SyncTester", UUID: server.OfflineUUID("SyncTester")}, conn.Send)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(sess)

	h := &handler{
		conn:    conn,
		srv:     srv,
		session: sess,
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for i := range h.hotbar {
		h.hotbar[i] = -1
	}

	stoneID, ok := world.ItemNameToID("minecraft:stone")
	if !ok {
		t.Fatal("missing minecraft:stone item ID")
	}
	shieldID, ok := world.ItemNameToID("minecraft:shield")
	if !ok {
		t.Fatal("missing minecraft:shield item ID")
	}

	// Main-hand sync should hydrate empty session slot from handler hotbar.
	h.heldSlot = 2
	sess.SetSelectedSlot(2)
	h.hotbar[2] = stoneID
	gotMainSlot := h.syncHeldHandSlot(server.HandMain)
	wantMainSlot := world.HotbarContainerOffset + 2
	if gotMainSlot != wantMainSlot {
		t.Fatalf("syncHeldHandSlot(HandMain) = %d, want %d", gotMainSlot, wantMainSlot)
	}
	if got := sess.InventorySlot(wantMainSlot); got.ResolvedItemID() != stoneID || got.Count != 1 {
		t.Fatalf("session slot %d = %+v, want 1x stone (%d)", wantMainSlot, got, stoneID)
	}

	// Off-hand sync returns OffHandContainerSlot and must not overwrite it with main-hand hotbar.
	gotOffSlot := h.syncHeldHandSlot(server.HandOffHand)
	if gotOffSlot != server.OffHandContainerSlot {
		t.Fatalf("syncHeldHandSlot(HandOffHand) = %d, want %d", gotOffSlot, server.OffHandContainerSlot)
	}
	if !sess.InventorySlot(server.OffHandContainerSlot).IsEmpty() {
		t.Fatalf("off-hand slot unexpectedly populated: %+v", sess.InventorySlot(server.OffHandContainerSlot))
	}

	// Non-empty off-hand slot synced to client emits PlayContainerSetSlot with containerId=0,
	// advancing stateID, exact slot index, and item payload.
	sess.SetInventorySlot(server.OffHandContainerSlot, world.NewItemStack(shieldID, 1))
	_ = raw.take(t) // drain any prior packets
	h.syncInventorySlot(server.OffHandContainerSlot)
	h.syncInventorySlot(-1)                         // out-of-range ignored
	h.syncInventorySlot(world.PlayerInventorySlots) // out-of-range ignored

	pkts := raw.take(t)
	if len(pkts) != 1 {
		t.Fatalf("emitted %d packets, want 1", len(pkts))
	}
	if pkts[0].ID != protocol.PlayContainerSetSlot {
		t.Fatalf("packet ID = %#x, want PlayContainerSetSlot (%#x)", pkts[0].ID, protocol.PlayContainerSetSlot)
	}
	r := pkts[0].Body()
	cid, err := r.VarInt()
	if err != nil || cid != 0 {
		t.Fatalf("containerId = %d (%v), want 0", cid, err)
	}
	stateID, err := r.VarInt()
	if err != nil || stateID <= 0 {
		t.Fatalf("stateID = %d (%v), want > 0", stateID, err)
	}
	slotIdx, err := r.Uint16()
	if err != nil || int(int16(slotIdx)) != server.OffHandContainerSlot {
		t.Fatalf("slot = %d (%v), want %d", int16(slotIdx), err, server.OffHandContainerSlot)
	}
	count, err := r.VarInt()
	if err != nil || count != 1 {
		t.Fatalf("item count = %d (%v), want 1", count, err)
	}
	itemID, err := r.VarInt()
	if err != nil || itemID != shieldID {
		t.Fatalf("item ID = %d (%v), want %d", itemID, err, shieldID)
	}
}
