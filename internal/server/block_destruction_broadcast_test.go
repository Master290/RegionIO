package server

import (
	"sync"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

type capturedDestrPacket struct {
	id   int32
	data []byte
}

func decodeBlockDestruction(t *testing.T, body []byte) (breakerID int32, x, y, z int, stage int8) {
	t.Helper()
	r := protocol.NewReader(body)
	var err error
	breakerID, err = r.VarInt()
	if err != nil {
		t.Fatalf("decode breakerID: %v", err)
	}
	x, y, z, err = r.Position()
	if err != nil {
		t.Fatalf("decode pos: %v", err)
	}
	b, err := r.ReadByte()
	if err != nil {
		t.Fatalf("decode stage: %v", err)
	}
	return breakerID, x, y, z, int8(b)
}

func decodeLevelEvent(t *testing.T, body []byte) (eventID int32, x, y, z int, data int32, global bool) {
	t.Helper()
	r := protocol.NewReader(body)
	var err error
	eventID, err = r.Int32()
	if err != nil {
		t.Fatalf("decode level event id: %v", err)
	}
	x, y, z, err = r.Position()
	if err != nil {
		t.Fatalf("decode level event pos: %v", err)
	}
	data, err = r.Int32()
	if err != nil {
		t.Fatalf("decode level event data: %v", err)
	}
	global, err = r.Bool()
	if err != nil {
		t.Fatalf("decode level event global: %v", err)
	}
	return eventID, x, y, z, data, global
}

func TestBlockDestructionCracksProgressClearAndLevelEvent(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	var (
		mu         sync.Mutex
		minerPkts  []capturedDestrPacket
		nearPkts   []capturedDestrPacket
		farPkts    []capturedDestrPacket
		netherPkts []capturedDestrPacket
	)
	record := func(dst *[]capturedDestrPacket) PacketSender {
		return func(id int32, body []byte) error {
			mu.Lock()
			*dst = append(*dst, capturedDestrPacket{id: id, data: append([]byte(nil), body...)})
			mu.Unlock()
			return nil
		}
	}

	miner, err := srv.RegisterPlayer(Profile{Name: "Miner", UUID: OfflineUUID("Miner")}, record(&minerPkts))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(miner)
	nearObs, err := srv.RegisterPlayer(Profile{Name: "NearObs", UUID: OfflineUUID("NearObs")}, record(&nearPkts))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(nearObs)
	farObs, err := srv.RegisterPlayer(Profile{Name: "FarObs", UUID: OfflineUUID("FarObs")}, record(&farPkts))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(farObs)
	netherObs, err := srv.RegisterPlayer(Profile{Name: "NetherObs", UUID: OfflineUUID("NetherObs")}, record(&netherPkts))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.UnregisterPlayer(netherObs)

	y := float64(world.FlatSurfaceY + 1)
	_ = srv.TeleportPlayer(miner, 8.5, y, 8.5, 0, 0)
	_ = srv.TeleportPlayer(nearObs, 12.5, y, 8.5, 0, 0)
	_ = srv.TeleportPlayer(farObs, 80.5, y, 8.5, 0, 0)
	netherObs.SetDimension(world.DimensionNether)
	_ = srv.SetPlayerGameMode(miner, GameModeSurvival)
	srv.SetPlayerViewDistance(nearObs, 4)

	pickID, ok := world.ItemNameToID("minecraft:iron_pickaxe")
	if !ok {
		t.Fatal("missing minecraft:iron_pickaxe")
	}
	miner.SetInventorySlot(miner.HeldInventorySlot(), world.NewItemStack(pickID, 1))

	bx, by, bz := 9, world.FlatSurfaceY+1, 8
	stoneSt, ok := world.BlockStateByName("minecraft:stone", nil)
	if !ok {
		t.Fatal("missing minecraft:stone")
	}
	cache := srv.DimensionChunks(world.DimensionOverworld)
	cache.SetBlock(bx, by, bz, stoneSt)

	// 1. Start digging -> tick progress -> verify progressive stages 0..9 on nearObs ONLY.
	mu.Lock()
	minerPkts, nearPkts, farPkts, netherPkts = nil, nil, nil, nil
	mu.Unlock()

	srv.HandlePlayerBlockBreakAction(miner, bx, by, bz, PlayerActionStartDestroyBlock, 1)
	ticksNeeded := srv.PlayerBlockTicksToBreak(miner, stoneSt)
	if ticksNeeded <= 1 {
		t.Fatalf("expected multi-tick stone break, got %d", ticksNeeded)
	}
	for i := 0; i < ticksNeeded; i++ {
		srv.TickAllPlayersBlockBreaking()
	}

	mu.Lock()
	nearStages := make([]int8, 0, len(nearPkts))
	for _, p := range nearPkts {
		if p.id == protocol.PlayBlockDestruction {
			eid, px, py, pz, stage := decodeBlockDestruction(t, p.data)
			if eid != miner.EntityID || px != bx || py != by || pz != bz {
				t.Fatalf("unexpected destruction target: eid=%d pos=(%d,%d,%d)", eid, px, py, pz)
			}
			nearStages = append(nearStages, stage)
		}
	}
	for _, p := range minerPkts {
		if p.id == protocol.PlayBlockDestruction {
			t.Fatal("breaker must NEVER receive PlayBlockDestruction for self")
		}
	}
	for _, p := range farPkts {
		if p.id == protocol.PlayBlockDestruction {
			t.Fatal("player > 32 blocks away must not receive PlayBlockDestruction")
		}
	}
	for _, p := range netherPkts {
		if p.id == protocol.PlayBlockDestruction {
			t.Fatal("other-dimension player must not receive PlayBlockDestruction")
		}
	}
	mu.Unlock()

	if len(nearStages) < 3 {
		t.Fatalf("expected progressive crack stages on nearObs, got %v", nearStages)
	}
	for i := 1; i < len(nearStages); i++ {
		if nearStages[i] <= nearStages[i-1] || nearStages[i] > 9 {
			t.Fatalf("crack stages not strictly increasing within 0..9: %v", nearStages)
		}
	}

	// 2. STOP_DESTROY_BLOCK finishes breaking -> clears cracks (-1) AND broadcasts LevelEvent 2001 to nearObs (not self).
	mu.Lock()
	minerPkts, nearPkts = nil, nil
	mu.Unlock()
	broken, _ := srv.HandlePlayerBlockBreakAction(miner, bx, by, bz, PlayerActionStopDestroyBlock, 1)
	if !broken {
		t.Fatal("expected STOP_DESTROY_BLOCK to break stone after full mining ticks")
	}

	mu.Lock()
	sawClearStage := false
	sawBreakLevelEvent := false
	for _, p := range nearPkts {
		if p.id == protocol.PlayBlockDestruction {
			eid, px, py, pz, stage := decodeBlockDestruction(t, p.data)
			if eid == miner.EntityID && px == bx && py == by && pz == bz && stage == -1 {
				sawClearStage = true
			}
		}
		if p.id == protocol.PlayLevelEvent {
			evID, px, py, pz, data, global := decodeLevelEvent(t, p.data)
			if evID == LevelEventParticlesDestroyBlock && px == bx && py == by && pz == bz && data == int32(stoneSt) && !global {
				sawBreakLevelEvent = true
			}
		}
	}
	for _, p := range minerPkts {
		if p.id == protocol.PlayLevelEvent {
			evID, _, _, _, _, _ := decodeLevelEvent(t, p.data)
			if evID == LevelEventParticlesDestroyBlock {
				t.Fatal("breaker must not receive own LevelEventParticlesDestroyBlock (client predicts locally)")
			}
		}
	}
	mu.Unlock()

	if !sawClearStage {
		t.Fatal("expected PlayBlockDestruction stage -1 on nearObs when block broke")
	}
	if !sawBreakLevelEvent {
		t.Fatal("expected PlayLevelEvent(2001, stone) on nearObs when block broke")
	}

	// 3. Moving out of reach while digging automatically clears crack overlay (-1) in original dimension!
	cache.SetBlock(bx, by, bz, stoneSt)
	mu.Lock()
	nearPkts = nil
	mu.Unlock()
	srv.HandlePlayerBlockBreakAction(miner, bx, by, bz, PlayerActionStartDestroyBlock, 1)
	srv.TickAllPlayersBlockBreaking()
	_ = srv.TeleportPlayer(miner, 40.5, y, 40.5, 0, 0)
	srv.TickAllPlayersBlockBreaking()

	mu.Lock()
	sawOutOfReachClear := false
	for _, p := range nearPkts {
		if p.id == protocol.PlayBlockDestruction {
			_, _, _, _, stage := decodeBlockDestruction(t, p.data)
			if stage == -1 {
				sawOutOfReachClear = true
			}
		}
	}
	mu.Unlock()
	if !sawOutOfReachClear {
		t.Fatal("expected PlayBlockDestruction(-1) when miner moved out of reach")
	}

	// 4. Creative break also emits LevelEventParticlesDestroyBlock (2001) to nearby observers.
	_ = srv.TeleportPlayer(miner, 8.5, y, 8.5, 0, 0)
	_ = srv.SetPlayerGameMode(miner, GameModeCreative)
	cache.SetBlock(bx, by, bz, stoneSt)
	mu.Lock()
	nearPkts = nil
	mu.Unlock()
	broken, _ = srv.HandlePlayerBlockBreakAction(miner, bx, by, bz, PlayerActionStartDestroyBlock, 1)
	if !broken {
		t.Fatal("expected creative break to succeed")
	}
	mu.Lock()
	sawCreativeLevelEvent := false
	for _, p := range nearPkts {
		if p.id == protocol.PlayLevelEvent {
			evID, px, py, pz, data, _ := decodeLevelEvent(t, p.data)
			if evID == LevelEventParticlesDestroyBlock && px == bx && py == by && pz == bz && data == int32(stoneSt) {
				sawCreativeLevelEvent = true
			}
		}
	}
	mu.Unlock()
	if !sawCreativeLevelEvent {
		t.Fatal("expected LevelEventParticlesDestroyBlock (2001) on creative break")
	}
}
