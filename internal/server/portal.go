package server

import (
	"math"
	"math/rand"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// Portal cooldown and warmup constants matching vanilla 26.1.2.
const (
	DefaultPortalCooldownTicks     = 300 // 15s (Entity.getDimensionChangingDelay)
	DefaultEndGatewayCooldownTicks = 100 // 5s (TheEndGatewayBlockEntity.COOLDOWN_TIME)
	EndGatewayOuterIslandRadius    = 1024.0
	EndDragonGatewayRingRadius     = 96.0
	EndDragonGatewayY              = 75
	EndDragonGatewayRingY          = EndDragonGatewayY
	EndDragonGatewayCount          = 20

	LevelEventSoundPortalTravel   int32 = 1032
	LevelEventPortalTravel        int32 = LevelEventSoundPortalTravel
	LevelEventSoundEndPortalSpawn int32 = 1038
	LevelEventEndPortalSpawn      int32 = LevelEventSoundEndPortalSpawn
	GameEventWinGame              byte  = 4

	// BlockEntityTypeEndGateway is BuiltInRegistries.BLOCK_ENTITY_TYPE index 22 ("minecraft:end_gateway").
	BlockEntityTypeEndGateway int32 = 22
)

// PortalTravelResult summarizes the outcome of a player or entity portal transition.
type PortalTravelResult struct {
	Travelled      bool
	FromDimension  string
	ToDimension    string
	DestX          float64
	DestY          float64
	DestZ          float64
	PortalCreated  bool
	PortalShape    world.PortalShape
	ShowEndCredits bool
}

// EndGatewayBlockEntity holds the server-side state for a minecraft:end_gateway block entity.
type EndGatewayBlockEntity struct {
	Dimension        string
	X, Y, Z          int
	Age              int64
	TeleportCooldown int
	ExitPortal       world.BlockPos
	HasExitPortal    bool
	ExactTeleport    bool
}

// ToUpdateTagNBT builds the ClientboundBlockEntityDataPacket (0x06) NBT payload
// for a minecraft:end_gateway block entity (Age, TeleportCooldown, exit_portal, ExactTeleport).
func (gw *EndGatewayBlockEntity) ToUpdateTagNBT() *nbt.Compound {
	c := nbt.NewCompound()
	if gw == nil {
		return c
	}
	c.Set("Age", nbt.Long(gw.Age))
	if gw.TeleportCooldown > 0 {
		c.Set("TeleportCooldown", nbt.Int(int32(gw.TeleportCooldown)))
	}
	if gw.HasExitPortal {
		c.Set("exit_portal", nbt.IntArray([]int32{
			int32(gw.ExitPortal.X),
			int32(gw.ExitPortal.Y),
			int32(gw.ExitPortal.Z),
		}))
	}
	if gw.ExactTeleport {
		c.Set("ExactTeleport", nbt.Byte(1))
	}
	return c
}

// EncodeEndGatewayBlockEntityPacket encodes ClientboundBlockEntityDataPacket (0x06)
// for a minecraft:end_gateway block entity (BlockEntityTypeEndGateway = 22).
func EncodeEndGatewayBlockEntityPacket(gw *EndGatewayBlockEntity) []byte {
	if gw == nil {
		return nil
	}
	return EncodeBlockEntityDataPacket(gw.X, gw.Y, gw.Z, BlockEntityTypeEndGateway, gw.ToUpdateTagNBT())
}

type serverPortalManager struct {
	mu             sync.Mutex
	gateways       map[dimBlockKey]*EndGatewayBlockEntity
	dragonGateways []int // remaining unspawned dragon gateway indices (0..19)
}

var serverPortalManagers sync.Map // map[*Server]*serverPortalManager

func defaultDragonGatewayOrder() []int {
	order := make([]int, EndDragonGatewayCount)
	for i := 0; i < EndDragonGatewayCount; i++ {
		order[i] = i
	}
	return order
}

func (s *Server) portalManager() *serverPortalManager {
	if s == nil {
		return &serverPortalManager{
			gateways:       make(map[dimBlockKey]*EndGatewayBlockEntity),
			dragonGateways: defaultDragonGatewayOrder(),
		}
	}
	if v, ok := serverPortalManagers.Load(s); ok {
		return v.(*serverPortalManager)
	}
	initMgr := &serverPortalManager{
		gateways:       make(map[dimBlockKey]*EndGatewayBlockEntity),
		dragonGateways: defaultDragonGatewayOrder(),
	}
	actual, _ := serverPortalManagers.LoadOrStore(s, initMgr)
	return actual.(*serverPortalManager)
}

type playerPortalState struct {
	mu                  sync.Mutex
	inPortal            bool
	portalCooldown      int
	portalTime          int
	seenCredits         bool
	pendingCreditsExit  bool
	hiddenForEndCredits bool
	hasEnteredNether    bool
	enteredOverworldX   float64
	enteredOverworldY   float64
	enteredOverworldZ   float64
}

var playerPortals sync.Map // map[*PlayerSession]*playerPortalState

func getPlayerPortalState(session *PlayerSession) *playerPortalState {
	if session == nil {
		return nil
	}
	if v, ok := playerPortals.Load(session); ok {
		return v.(*playerPortalState)
	}
	actual, _ := playerPortals.LoadOrStore(session, &playerPortalState{})
	return actual.(*playerPortalState)
}

// ClearPlayerPortalCooldown resets session's in-portal guard, cooldown, and
// warmup timer so the player can trigger portal travel again immediately.
func (s *Server) ClearPlayerPortalCooldown(session *PlayerSession) {
	if session == nil {
		return
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.inPortal = false
	st.portalCooldown = 0
	st.portalTime = 0
	st.mu.Unlock()
}

// PlayerPortalCooldown returns session's remaining portal cooldown in ticks.
func (s *Server) PlayerPortalCooldown(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.portalCooldown
}

// SetPlayerPortalCooldown sets session's portal cooldown in ticks.
func (s *Server) SetPlayerPortalCooldown(session *PlayerSession, ticks int) {
	if session == nil {
		return
	}
	if ticks < 0 {
		ticks = 0
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.portalCooldown = ticks
	if ticks == 0 {
		st.inPortal = false
	}
	st.mu.Unlock()
}

// PlayerPortalTime returns session's accumulated Nether portal warmup ticks.
func (s *Server) PlayerPortalTime(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.portalTime
}

// SetPlayerPortalTime sets session's accumulated Nether portal warmup ticks.
func (s *Server) SetPlayerPortalTime(session *PlayerSession, ticks int) {
	if session == nil {
		return
	}
	if ticks < 0 {
		ticks = 0
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.portalTime = ticks
	st.mu.Unlock()
}

// PlayerSeenCredits reports whether session has already completed the End exit portal credits.
func (s *Server) PlayerSeenCredits(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.seenCredits
}

// SetPlayerSeenCredits updates whether session has seen the End exit portal credits.
func (s *Server) SetPlayerSeenCredits(session *PlayerSession, seen bool) {
	if session == nil {
		return
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.seenCredits = seen
	st.mu.Unlock()
}

// HasPendingEndCreditsExit reports whether session is currently viewing the End Poem /
// credits after stepping into the End exit portal for the first time and is awaiting
// a client respawn packet (ClientCommandPerformRespawn).
func (s *Server) HasPendingEndCreditsExit(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.pendingCreditsExit
}

// CompleteEndCreditsExit consumes a pending End Poem / credits exit flag for session.
func (s *Server) CompleteEndCreditsExit(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	wasPending := st.pendingCreditsExit
	st.pendingCreditsExit = false
	st.mu.Unlock()
	return wasPending
}

// HiddenForEndCredits reports whether session is currently hidden from End
// observers while viewing the End Poem / credits before PERFORM_RESPAWN.
func (session *PlayerSession) HiddenForEndCredits() bool {
	if session == nil {
		return false
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.hiddenForEndCredits
}

func (s *Server) clearHiddenForEndCredits(session *PlayerSession) {
	if session == nil {
		return
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.hiddenForEndCredits = false
	st.mu.Unlock()
}

// EnteredNetherPosition returns the Overworld coordinates where session most recently
// entered a Nether portal (used by the "Subspace Bubble" / minecraft:nether/fast_travel
// advancement when returning to the Overworld).
func (s *Server) EnteredNetherPosition(session *PlayerSession) (x, y, z float64, ok bool) {
	if session == nil {
		return 0, 0, 0, false
	}
	st := getPlayerPortalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.enteredOverworldX, st.enteredOverworldY, st.enteredOverworldZ, st.hasEnteredNether
}

// PlayerNetherPortalWaitTicks returns the number of ticks a player must stand in
// a Nether portal before travelling, controlled by playersNetherPortalDefaultDelay
// (default 80 in Survival/Adventure) and playersNetherPortalCreativeDelay (default 1 in Creative/Invulnerable).
func (s *Server) PlayerNetherPortalWaitTicks(session *PlayerSession) int {
	if session == nil {
		return 80
	}
	if session.Snapshot().GameMode == GameModeCreative || session.Abilities().Invulnerable {
		if s != nil {
			if v := s.GameRuleInt("playersNetherPortalCreativeDelay"); v >= 0 {
				return v
			}
		}
		return 1
	}
	if s != nil {
		if v := s.GameRuleInt("playersNetherPortalDefaultDelay"); v >= 0 {
			return v
		}
	}
	return 80
}

// CheckPlayerPortal inspects the blocks overlapping session's feet and body in
// their current dimension and triggers Nether, End portal, or End gateway travel
// when the player steps into a portal block (respecting inPortal and portalCooldown).
func (s *Server) CheckPlayerPortal(session *PlayerSession) (PortalTravelResult, error) {
	if s == nil || session == nil || session.IsDead() {
		return PortalTravelResult{}, nil
	}
	cache := s.PlayerChunks(session)
	if cache == nil {
		return PortalTravelResult{}, nil
	}
	snap := session.Snapshot()
	bx := int(math.Floor(snap.X))
	by := int(math.Floor(snap.Y))
	bz := int(math.Floor(snap.Z))

	feetName := world.BlockName(cache.GetBlock(bx, by, bz))
	bodyName := world.BlockName(cache.GetBlock(bx, by+1, bz))

	inNetherPortal := feetName == "minecraft:nether_portal" || bodyName == "minecraft:nether_portal"
	inEndPortal := feetName == "minecraft:end_portal" || bodyName == "minecraft:end_portal"
	inEndGateway := feetName == "minecraft:end_gateway" || bodyName == "minecraft:end_gateway"

	st := getPlayerPortalState(session)
	if !inNetherPortal && !inEndPortal && !inEndGateway {
		st.mu.Lock()
		st.inPortal = false
		st.mu.Unlock()
		return PortalTravelResult{}, nil
	}

	st.mu.Lock()
	blocked := st.inPortal || st.portalCooldown > 0
	st.mu.Unlock()
	if blocked {
		return PortalTravelResult{}, nil
	}

	if inEndGateway {
		gy := by
		if feetName != "minecraft:end_gateway" && bodyName == "minecraft:end_gateway" {
			gy = by + 1
		}
		return s.TravelThroughEndGateway(session, bx, gy, bz)
	}
	if inEndPortal {
		return s.TravelThroughEndPortal(session)
	}
	return s.TravelThroughNetherPortal(session)
}

// HandlePlayerMovePortal inspects portal blocks at session's position during a
// movement packet. Instant portals (End portal / End gateway) trigger on contact
// when not blocked by pendingCreditsExit, inPortal, or portalCooldown; Nether portals
// wait for 20 TPS TickPlayerPortal warmup (80 ticks in Survival, 1 in Creative).
func (s *Server) HandlePlayerMovePortal(session *PlayerSession) (PortalTravelResult, error) {
	if s == nil || session == nil || session.IsDead() {
		return PortalTravelResult{}, nil
	}
	cache := s.PlayerChunks(session)
	if cache == nil {
		return PortalTravelResult{}, nil
	}
	snap := session.Snapshot()
	bx := int(math.Floor(snap.X))
	by := int(math.Floor(snap.Y))
	bz := int(math.Floor(snap.Z))

	feetName := world.BlockName(cache.GetBlock(bx, by, bz))
	bodyName := world.BlockName(cache.GetBlock(bx, by+1, bz))

	inNetherPortal := feetName == "minecraft:nether_portal" || bodyName == "minecraft:nether_portal"
	inEndPortal := feetName == "minecraft:end_portal" || bodyName == "minecraft:end_portal"
	inEndGateway := feetName == "minecraft:end_gateway" || bodyName == "minecraft:end_gateway"

	st := getPlayerPortalState(session)
	if !inNetherPortal && !inEndPortal && !inEndGateway {
		st.mu.Lock()
		st.inPortal = false
		st.mu.Unlock()
		return PortalTravelResult{}, nil
	}

	st.mu.Lock()
	blocked := st.pendingCreditsExit || st.inPortal || st.portalCooldown > 0
	st.mu.Unlock()
	if blocked {
		return PortalTravelResult{}, nil
	}

	if inEndGateway {
		gy := by
		if feetName != "minecraft:end_gateway" && bodyName == "minecraft:end_gateway" {
			gy = by + 1
		}
		return s.TravelThroughEndGateway(session, bx, gy, bz)
	}
	if inEndPortal {
		return s.enterEndPortalFromGameplay(session)
	}
	return PortalTravelResult{}, nil
}

// TickPlayerPortal advances one 20 TPS tick of portal warmup/cooldown for session:
//   - Outside a portal: resets inPortal=false, decays portalTime by 4/tick (down to 0),
//     and decrements portalCooldown by 1/tick (down to 0).
//   - Inside a Nether portal (when !inPortal && portalCooldown == 0): increments
//     portalTime by 1/tick and triggers TravelThroughNetherPortal once
//     portalTime >= PlayerNetherPortalWaitTicks(session) (80 in Survival, 1 in Creative).
//   - Inside an End portal or End gateway (when !inPortal && portalCooldown == 0):
//     triggers immediate travel.
func (s *Server) TickPlayerPortal(session *PlayerSession) (PortalTravelResult, error) {
	if s == nil || session == nil || session.IsDead() {
		return PortalTravelResult{}, nil
	}
	cache := s.PlayerChunks(session)
	if cache == nil {
		return PortalTravelResult{}, nil
	}
	snap := session.Snapshot()
	bx := int(math.Floor(snap.X))
	by := int(math.Floor(snap.Y))
	bz := int(math.Floor(snap.Z))

	feetName := world.BlockName(cache.GetBlock(bx, by, bz))
	bodyName := world.BlockName(cache.GetBlock(bx, by+1, bz))

	inNetherPortal := feetName == "minecraft:nether_portal" || bodyName == "minecraft:nether_portal"
	inEndPortal := feetName == "minecraft:end_portal" || bodyName == "minecraft:end_portal"
	inEndGateway := feetName == "minecraft:end_gateway" || bodyName == "minecraft:end_gateway"

	st := getPlayerPortalState(session)
	if !inNetherPortal && !inEndPortal && !inEndGateway {
		st.mu.Lock()
		st.inPortal = false
		if st.portalTime > 0 {
			st.portalTime -= 4
			if st.portalTime < 0 {
				st.portalTime = 0
			}
		}
		if st.portalCooldown > 0 {
			st.portalCooldown--
		}
		st.mu.Unlock()
		return PortalTravelResult{}, nil
	}

	st.mu.Lock()
	if st.pendingCreditsExit || st.inPortal || st.portalCooldown > 0 {
		if st.portalCooldown > 0 {
			st.portalCooldown = DefaultPortalCooldownTicks
		}
		st.mu.Unlock()
		return PortalTravelResult{}, nil
	}
	if inEndGateway {
		st.mu.Unlock()
		gy := by
		if feetName != "minecraft:end_gateway" && bodyName == "minecraft:end_gateway" {
			gy = by + 1
		}
		return s.TravelThroughEndGateway(session, bx, gy, bz)
	}
	if inEndPortal {
		st.mu.Unlock()
		return s.enterEndPortalFromGameplay(session)
	}
	st.portalTime++
	curTime := st.portalTime
	st.mu.Unlock()

	waitTicks := s.PlayerNetherPortalWaitTicks(session)
	if curTime >= waitTicks {
		return s.TravelThroughNetherPortal(session)
	}
	return PortalTravelResult{}, nil
}

// TickPortals advances portal warmup/cooldown for all online players, active
// non-player entities, End gateway block entities, and Nether portal random-tick
// zombified_piglin spawns.
func (s *Server) TickPortals() {
	if s == nil {
		return
	}
	mgr := s.portalManager()
	mgr.mu.Lock()
	for _, gw := range mgr.gateways {
		gw.Age++
		if gw.TeleportCooldown > 0 {
			gw.TeleportCooldown--
		}
	}
	mgr.mu.Unlock()

	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, p := range s.players {
		sessions = append(sessions, p)
	}
	s.playersMu.RUnlock()
	for _, p := range sessions {
		_, _ = s.TickPlayerPortal(p)
	}

	if s.entities != nil {
		all := s.entities.All()
		for i := range all {
			ent := &all[i]
			if ent.PortalCooldown > 0 || ent.InPortal || ent.PortalTime > 0 {
				_, _ = s.CheckEntityPortal(ent.ID)
			}
		}
	}

	if s.DoMobSpawning() && s.Difficulty() > DifficultyPeaceful {
		for _, dim := range []string{world.DimensionOverworld, world.DimensionNether} {
			cache := s.DimensionChunks(dim)
			if cache == nil {
				continue
			}
			for _, poi := range cache.PortalPOIs() {
				// Vanilla randomTickSpeed = 3 out of 4096 blocks per section per tick.
				if rand.Intn(4096) < 3 {
					_, _ = s.TrySpawnPortalZombifiedPiglin(dim, poi.Pos.X, poi.Pos.Y, poi.Pos.Z, nil)
				}
			}
		}
	}
}
