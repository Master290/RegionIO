package server

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

const (
	// MaxFloatingTicks is the vanilla ServerGamePacketListenerImpl.aboveGroundTickCount
	// threshold (80 ticks = 4 seconds at 20 TPS) before kicking a hovering Survival/Adventure
	// player when allow-flight=false.
	MaxFloatingTicks = 80

	// HoverMinDeltaY is the vanilla vertical velocity threshold (-0.03125 blocks/tick)
	// above which an unsupported airborne player is considered hovering/ascending.
	HoverMinDeltaY = -0.03125

	// SurvivalInteractReach and CreativeInteractReach are vanilla interaction reach
	// limits in blocks (with InteractEntityMargin added for entity bounding-box / latency slack).
	SurvivalInteractReach = 6.0
	CreativeInteractReach = 7.0
	InteractEntityMargin  = 0.5

	// MaxPlayerMoveStep is the maximum single-packet movement distance (blocks) allowed
	// for on-foot Survival/Adventure players before rubberbanding.
	MaxPlayerMoveStep       = 100.0
	MaxPlayerElytraMoveStep = 300.0

	maxPlayerWorldCoordXZ = 30_000_000.0
	maxPlayerWorldCoordY  = 20_000_000.0

	// MSPTWindowSize is the rolling ring buffer length (100 ticks = 5 seconds at 20 TPS)
	// used for /mspt statistics.
	MSPTWindowSize = 100
)

// TickSubsystem identifies a timed 20-TPS server tick subsystem for /debug start|stop.
type TickSubsystem int

const (
	TickSubsystemPlayers TickSubsystem = iota
	TickSubsystemEntitiesAI
	TickSubsystemBlockUpdates
	TickSubsystemRandomTicks
	TickSubsystemContainersWorkstations
	TickSubsystemWorldEvents
	TickSubsystemDatapacks
	tickSubsystemCount
)

var tickSubsystemNames = [tickSubsystemCount]string{
	TickSubsystemPlayers:                "players",
	TickSubsystemEntitiesAI:             "entities_ai",
	TickSubsystemBlockUpdates:           "block_updates",
	TickSubsystemRandomTicks:            "random_ticks",
	TickSubsystemContainersWorkstations: "containers_workstations",
	TickSubsystemWorldEvents:            "world_events",
	TickSubsystemDatapacks:              "datapacks",
}

// String returns the canonical snake_case name of the tick subsystem.
func (ts TickSubsystem) String() string {
	if ts >= 0 && ts < tickSubsystemCount {
		return tickSubsystemNames[ts]
	}
	return "unknown"
}

// AntiFlightResult summarizes the outcome of one movement or tick anti-flight check.
type AntiFlightResult struct {
	Floating            bool
	FloatingTicks       int
	ShouldKickForFlying bool
}

// TickMSPTStats holds rolling MSPT and estimated TPS metrics over the last up to 100 ticks.
type TickMSPTStats struct {
	Samples      int
	MinMSPT      float64
	MeanMSPT     float64
	P95MSPT      float64
	MaxMSPT      float64
	EstimatedTPS float64
}

// DebugSubsystemStats holds aggregated timing statistics for one tick subsystem
// during a /debug start..stop profiling session.
type DebugSubsystemStats struct {
	Name      string
	TotalTime time.Duration
	Calls     int64
	MeanMSPT  float64
	Percent   float64
}

// DebugProfileReport summarizes a completed /debug start..stop profiling session.
type DebugProfileReport struct {
	StartedAt    time.Time
	StoppedAt    time.Time
	Elapsed      time.Duration
	Ticks        int64
	EffectiveTPS float64
	Subsystems   []DebugSubsystemStats
	ByName       map[string]DebugSubsystemStats
}

type playerAntiCheatState struct {
	floatingTicks      int
	clientIsFloating   bool
	movedSinceLastTick bool
	lastAckedTeleport  int32
}

type serverAntiCheatProfiler struct {
	// Property overrides & per-player anti-flight state.
	mu sync.Mutex

	allowFlightOverrideSet bool
	allowFlightOverride    bool

	pvpOverrideSet bool
	pvpOverride    bool

	allowNetherOverrideSet bool
	allowNetherOverride    bool

	spawnAnimalsDisabled bool

	players map[[16]byte]*playerAntiCheatState

	// Lock-free rolling 100-tick MSPT ring buffer.
	tickCount     atomic.Uint64
	tickDurations [MSPTWindowSize]atomic.Int64

	// Unified tick overload counters and last completed phase timings
	// (shared by /mspt, /debug, TickMetrics, and StepServerTick).
	overloadWarnings atomic.Int64
	skippedTicks     atomic.Int64
	phaseMu          sync.RWMutex
	lastPhaseOrder   []string
	lastPhases       TickPhaseDurations

	// Detailed per-subsystem debug profiler (/debug start|stop).
	// Zero overhead when debugActive is false (single atomic bool check).
	debugMu        sync.Mutex
	debugActive    atomic.Bool
	debugStartedAt time.Time
	debugTicks     atomic.Int64
	subNanos       [tickSubsystemCount]atomic.Int64
	subCalls       [tickSubsystemCount]atomic.Int64
}

type antiCheatProfilerRegistry struct {
	mu       sync.RWMutex
	byServer map[*Server]*serverAntiCheatProfiler
}

var antiCheatProfilerReg antiCheatProfilerRegistry

func init() {
	registerServerCleanup(cleanupAntiCheatProfilerServer)
	registerServerPlayerCleanup(cleanupAntiCheatProfilerPlayer)
}

func cleanupAntiCheatProfilerServer(s *Server) {
	if s == nil {
		return
	}
	antiCheatProfilerReg.mu.Lock()
	if antiCheatProfilerReg.byServer != nil {
		delete(antiCheatProfilerReg.byServer, s)
	}
	antiCheatProfilerReg.mu.Unlock()
}

func cleanupAntiCheatProfilerPlayer(s *Server, session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	antiCheatProfilerReg.mu.RLock()
	var st *serverAntiCheatProfiler
	if antiCheatProfilerReg.byServer != nil {
		st = antiCheatProfilerReg.byServer[s]
	}
	antiCheatProfilerReg.mu.RUnlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	if st.players != nil {
		delete(st.players, session.Profile.UUID)
	}
	st.mu.Unlock()
}

func (s *Server) antiCheatProfiler() *serverAntiCheatProfiler {
	if s == nil {
		return nil
	}
	antiCheatProfilerReg.mu.RLock()
	if antiCheatProfilerReg.byServer != nil {
		if st := antiCheatProfilerReg.byServer[s]; st != nil {
			antiCheatProfilerReg.mu.RUnlock()
			return st
		}
	}
	antiCheatProfilerReg.mu.RUnlock()

	antiCheatProfilerReg.mu.Lock()
	defer antiCheatProfilerReg.mu.Unlock()
	if antiCheatProfilerReg.byServer == nil {
		antiCheatProfilerReg.byServer = make(map[*Server]*serverAntiCheatProfiler)
	}
	if st := antiCheatProfilerReg.byServer[s]; st != nil {
		return st
	}
	st := &serverAntiCheatProfiler{
		players: make(map[[16]byte]*playerAntiCheatState),
	}
	antiCheatProfilerReg.byServer[s] = st
	return st
}

// ---------------------------------------------------------------------------
// Server property accessors & enforcement helpers
// ---------------------------------------------------------------------------

// AllowFlight reports whether survival flight anti-cheat is relaxed (allow-flight).
func (s *Server) AllowFlight() bool {
	if s == nil {
		return false
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	overridden := st.allowFlightOverrideSet
	val := st.allowFlightOverride
	st.mu.Unlock()
	if overridden {
		return val
	}
	return s.cfg.AllowFlight
}

// SetAllowFlight toggles whether survival flight anti-cheat is relaxed.
// Enabling allow-flight immediately resets all players' floating tick counters.
func (s *Server) SetAllowFlight(allow bool) {
	if s == nil {
		return
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	st.allowFlightOverrideSet = true
	st.allowFlightOverride = allow
	if allow {
		for _, pst := range st.players {
			if pst != nil {
				pst.floatingTicks = 0
				pst.clientIsFloating = false
			}
		}
	}
	st.mu.Unlock()
}

// PVP reports whether player-versus-player combat is enabled, honoring both
// server.properties `pvp` and the vanilla `pvp` game rule.
func (s *Server) PVP() bool {
	if s == nil {
		return true
	}
	if !s.PvP() {
		return false
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	overridden := st.pvpOverrideSet
	val := st.pvpOverride
	st.mu.Unlock()
	if overridden {
		return val
	}
	return s.cfg.PvP
}

// SetPVP sets whether player-versus-player combat is enabled and keeps the
// `pvp` game rule synchronized.
func (s *Server) SetPVP(enabled bool) {
	if s == nil {
		return
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	st.pvpOverrideSet = true
	st.pvpOverride = enabled
	st.mu.Unlock()
	s.SetPvP(enabled)
}

// AllowNether reports whether Nether portal travel is enabled, honoring both
// server.properties `allow-nether` and the vanilla `allowEnteringNetherUsingPortals` game rule.
func (s *Server) AllowNether() bool {
	if s == nil {
		return true
	}
	if !s.AllowEnteringNetherUsingPortals() {
		return false
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	overridden := st.allowNetherOverrideSet
	val := st.allowNetherOverride
	st.mu.Unlock()
	if overridden {
		return val
	}
	return true
}

// SetAllowNether sets whether Nether portal travel is enabled and synchronizes
// the `allowEnteringNetherUsingPortals` game rule.
func (s *Server) SetAllowNether(allow bool) {
	if s == nil {
		return
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	st.allowNetherOverrideSet = true
	st.allowNetherOverride = allow
	st.mu.Unlock()
	s.SetAllowEnteringNetherUsingPortals(allow)
}

// SpawnAnimals reports whether passive animal natural spawning is enabled
// (server.properties `spawn-animals`, default true).
func (s *Server) SpawnAnimals() bool {
	if s == nil {
		return true
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	disabled := st.spawnAnimalsDisabled
	st.mu.Unlock()
	return !disabled
}

// SetSpawnAnimals enables or disables passive animal natural spawning.
func (s *Server) SetSpawnAnimals(allow bool) {
	if s == nil {
		return
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	st.spawnAnimalsDisabled = !allow
	st.mu.Unlock()
}

// ApplyPropertiesFile applies runtime server.properties flags (allow-nether,
// spawn-animals, spawn-monsters, pvp, allow-flight) onto s if the file exists.
func (s *Server) ApplyPropertiesFile(path string) error {
	if s == nil || strings.TrimSpace(path) == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()
	return s.ApplyProperties(f)
}

// ApplyProperties parses runtime boolean flags (allow-nether, spawn-animals,
// spawn-monsters, pvp, allow-flight) from r and applies them onto s.
func (s *Server) ApplyProperties(r io.Reader) error {
	if s == nil || r == nil {
		return nil
	}
	scanner := bufio.NewScanner(r)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		key, val, ok := splitPropertyLine(line)
		if !ok {
			continue
		}
		val = strings.TrimSpace(unescapePropertyValue(val))
		switch strings.ToLower(key) {
		case "allow-nether":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("server.properties:%d: invalid allow-nether %q", lineNo, val)
			}
			s.SetAllowNether(b)
		case "spawn-animals":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("server.properties:%d: invalid spawn-animals %q", lineNo, val)
			}
			s.SetSpawnAnimals(b)
		case "spawn-monsters":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("server.properties:%d: invalid spawn-monsters %q", lineNo, val)
			}
			s.SetSpawnMonsters(b)
		case "pvp":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("server.properties:%d: invalid pvp %q", lineNo, val)
			}
			s.SetPVP(b)
		case "allow-flight":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("server.properties:%d: invalid allow-flight %q", lineNo, val)
			}
			s.SetAllowFlight(b)
		}
	}
	return scanner.Err()
}

// ---------------------------------------------------------------------------
// Anti-Flight, Reach, and Movement Speed Validation
// ---------------------------------------------------------------------------

// ResetPlayerFloatingTicks resets session's consecutive airborne floating counter.
func (s *Server) ResetPlayerFloatingTicks(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	if pst := st.players[session.Profile.UUID]; pst != nil {
		pst.floatingTicks = 0
		pst.clientIsFloating = false
		pst.lastAckedTeleport = session.LastAckedTeleportID()
	}
	st.mu.Unlock()
}

// PlayerFloatingTicks returns session's current consecutive unsupported floating tick count.
func (s *Server) PlayerFloatingTicks(session *PlayerSession) int {
	if s == nil || session == nil {
		return 0
	}
	st := s.antiCheatProfiler()
	st.mu.Lock()
	var n int
	if pst := st.players[session.Profile.UUID]; pst != nil {
		n = pst.floatingTicks
	}
	st.mu.Unlock()
	return n
}

func (s *Server) isPlayerMountedForAntiCheat(session *PlayerSession) bool {
	if s == nil || session == nil {
		return false
	}
	if s.PlayerMountedVehicle(session) != 0 ||
		s.PlayerMountedEquine(session) != 0 ||
		s.PlayerMountedCamel(session) != 0 ||
		s.MountedVehicleOfEntity(session, session.EntityID) != 0 {
		return true
	}
	return false
}

func isAntiFlightExemptBlock(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	if state == world.StateWater || state == world.StateLava || world.IsBubbleColumnBlock(state) || world.IsWaterlogged(state) {
		return true
	}
	name := world.BlockName(state)
	switch name {
	case "minecraft:water", "minecraft:lava", "minecraft:bubble_column",
		"minecraft:cobweb", "minecraft:ladder", "minecraft:vine",
		"minecraft:scaffolding",
		"minecraft:weeping_vines", "minecraft:weeping_vines_plant",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant",
		"minecraft:cave_vines", "minecraft:cave_vines_plant",
		"minecraft:powder_snow":
		return true
	default:
		return false
	}
}

func (s *Server) isPlayerInAntiFlightExemptMedium(session *PlayerSession, x, y, z float64) bool {
	if s == nil || session == nil {
		return false
	}
	cache := s.PlayerChunks(session)
	if cache == nil {
		return false
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	if by >= cache.MinY() && by < cache.MaxY() {
		if isAntiFlightExemptBlock(cache.GetBlock(bx, by, bz)) {
			return true
		}
	}
	if by+1 >= cache.MinY() && by+1 < cache.MaxY() {
		if isAntiFlightExemptBlock(cache.GetBlock(bx, by+1, bz)) {
			return true
		}
	}
	return false
}

func (s *Server) isPlayerAntiFlightExempt(session *PlayerSession, snap PlayerSnapshot, onGround bool) bool {
	if s == nil || session == nil || session.IsDead() {
		return true
	}
	if s.AllowFlight() {
		return true
	}
	if onGround {
		return true
	}
	if snap.GameMode != GameModeSurvival && snap.GameMode != GameModeAdventure {
		return true
	}
	if session.CanFly() || session.IsFlying() || session.IsFallFlying() {
		return true
	}
	if s.isPlayerMountedForAntiCheat(session) {
		return true
	}
	if session.HasPlayerEffect(EffectLevitation) || session.HasPlayerEffect(EffectSlowFalling) {
		return true
	}
	if s.isPlayerInAntiFlightExemptMedium(session, snap.X, snap.Y, snap.Z) {
		return true
	}
	return false
}

// StepPlayerAntiFlight evaluates one player movement update for survival/adventure
// flight anti-cheat (allow-flight=false). Returns ShouldKickForFlying=true once
// the player has floated unsupported with dy >= -0.03125 for MaxFloatingTicks (80)
// consecutive ticks.
func (s *Server) StepPlayerAntiFlight(session *PlayerSession, prevY, curY float64, onGround bool) AntiFlightResult {
	if s == nil || session == nil {
		return AntiFlightResult{}
	}
	snap := session.Snapshot()
	ackID := session.LastAckedTeleportID()

	st := s.antiCheatProfiler()
	st.mu.Lock()
	pst := st.players[session.Profile.UUID]
	if pst == nil {
		pst = &playerAntiCheatState{lastAckedTeleport: ackID}
		st.players[session.Profile.UUID] = pst
	}
	pst.movedSinceLastTick = true
	if ackID != pst.lastAckedTeleport {
		pst.lastAckedTeleport = ackID
		pst.floatingTicks = 0
		pst.clientIsFloating = false
		st.mu.Unlock()
		return AntiFlightResult{}
	}
	st.mu.Unlock()

	exempt := s.isPlayerAntiFlightExempt(session, snap, onGround)
	dy := curY - prevY
	floating := !exempt && dy >= HoverMinDeltaY

	st.mu.Lock()
	pst = st.players[session.Profile.UUID]
	if pst == nil {
		pst = &playerAntiCheatState{lastAckedTeleport: ackID}
		st.players[session.Profile.UUID] = pst
	}
	if !floating {
		pst.clientIsFloating = false
		pst.floatingTicks = 0
		st.mu.Unlock()
		return AntiFlightResult{}
	}
	pst.clientIsFloating = true
	pst.floatingTicks++
	ticks := pst.floatingTicks
	st.mu.Unlock()

	return AntiFlightResult{
		Floating:            true,
		FloatingTicks:       ticks,
		ShouldKickForFlying: ticks >= MaxFloatingTicks,
	}
}

// TickAllPlayersAntiFlight advances the 20-TPS server-side anti-flight counter
// for players who are currently floating without sending movement packets, and
// disconnects any player who reaches MaxFloatingTicks with
// "multiplayer.disconnect.flying".
func (s *Server) TickAllPlayersAntiFlight() int {
	if s == nil || s.PlayerCount() == 0 {
		return 0
	}
	if s.AllowFlight() {
		return 0
	}
	players := s.onlinePlayersSnapshot()
	if len(players) == 0 {
		return 0
	}
	st := s.antiCheatProfiler()
	kicked := 0
	for _, session := range players {
		if session == nil || session.IsDead() {
			continue
		}
		ackID := session.LastAckedTeleportID()
		st.mu.Lock()
		pst := st.players[session.Profile.UUID]
		if pst == nil {
			st.mu.Unlock()
			continue
		}
		if ackID != pst.lastAckedTeleport {
			pst.lastAckedTeleport = ackID
			pst.floatingTicks = 0
			pst.clientIsFloating = false
			pst.movedSinceLastTick = false
			st.mu.Unlock()
			continue
		}
		if pst.movedSinceLastTick {
			pst.movedSinceLastTick = false
			st.mu.Unlock()
			continue
		}
		wasFloating := pst.clientIsFloating
		st.mu.Unlock()

		if !wasFloating {
			continue
		}
		snap := session.Snapshot()
		if s.isPlayerAntiFlightExempt(session, snap, snap.OnGround) {
			st.mu.Lock()
			if cur := st.players[session.Profile.UUID]; cur != nil {
				cur.clientIsFloating = false
				cur.floatingTicks = 0
			}
			st.mu.Unlock()
			continue
		}
		st.mu.Lock()
		var ticks int
		if cur := st.players[session.Profile.UUID]; cur != nil {
			cur.floatingTicks++
			ticks = cur.floatingTicks
		}
		st.mu.Unlock()

		if ticks >= MaxFloatingTicks {
			if session.send != nil {
				_ = session.send(protocol.PlayDisconnect, EncodeDisconnectPacket(TranslatableComponent("multiplayer.disconnect.flying")))
			}
			s.UnregisterPlayer(session)
			kicked++
		}
	}
	return kicked
}

// ValidatePlayerInteractReach reports whether target point (tx, ty, tz) is within
// vanilla interaction reach of session (6.0 blocks in Survival/Adventure, 7.0 blocks
// in Creative/Spectator, plus InteractEntityMargin = 0.5 blocks).
func (s *Server) ValidatePlayerInteractReach(session *PlayerSession, tx, ty, tz float64) bool {
	if session == nil {
		return false
	}
	if math.IsNaN(tx) || math.IsNaN(ty) || math.IsNaN(tz) ||
		math.IsInf(tx, 0) || math.IsInf(ty, 0) || math.IsInf(tz, 0) {
		return false
	}
	snap := session.Snapshot()
	maxReach := SurvivalInteractReach + InteractEntityMargin
	if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
		maxReach = CreativeInteractReach + InteractEntityMargin
	}
	maxSq := maxReach * maxReach

	dx := tx - snap.X
	dz := tz - snap.Z
	dyFeet := ty - snap.Y
	dyEye := ty - (snap.Y + 1.62)
	distFeetSq := dx*dx + dyFeet*dyFeet + dz*dz
	distEyeSq := dx*dx + dyEye*dyEye + dz*dz
	return distFeetSq <= maxSq || distEyeSq <= maxSq
}

// ValidatePlayerMoveStep checks whether a single-packet player position step from
// (fromX, fromY, fromZ) to (toX, toY, toZ) is sane, preserving Creative/Spectator,
// initial spawn moves, Elytra gliding, vehicle riding, and the vanilla
// disablePlayerMovementCheck / disableElytraMovementCheck game rules.
func (s *Server) ValidatePlayerMoveStep(session *PlayerSession, fromX, fromY, fromZ, toX, toY, toZ float64) bool {
	if math.IsNaN(toX) || math.IsNaN(toY) || math.IsNaN(toZ) ||
		math.IsInf(toX, 0) || math.IsInf(toY, 0) || math.IsInf(toZ, 0) {
		return false
	}
	if math.Abs(toX) > maxPlayerWorldCoordXZ || math.Abs(toZ) > maxPlayerWorldCoordXZ || math.Abs(toY) > maxPlayerWorldCoordY {
		return false
	}
	if session == nil {
		return true
	}
	if s != nil && s.DisablePlayerMovementCheck() {
		return true
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
		return true
	}
	if fromX == 0 && fromY == 0 && fromZ == 0 {
		return true
	}
	if s != nil && s.isPlayerMountedForAntiCheat(session) {
		dx := toX - fromX
		dy := toY - fromY
		dz := toZ - fromZ
		return dx*dx+dy*dy+dz*dz <= MaxPlayerElytraMoveStep*MaxPlayerElytraMoveStep
	}
	if session.IsFallFlying() {
		if s != nil && s.DisableElytraMovementCheck() {
			return true
		}
		dx := toX - fromX
		dy := toY - fromY
		dz := toZ - fromZ
		return dx*dx+dy*dy+dz*dz <= MaxPlayerElytraMoveStep*MaxPlayerElytraMoveStep
	}
	dx := toX - fromX
	dy := toY - fromY
	dz := toZ - fromZ
	return dx*dx+dz*dz <= MaxPlayerMoveStep*MaxPlayerMoveStep && math.Abs(dy) <= MaxPlayerElytraMoveStep
}

// ---------------------------------------------------------------------------
// Rolling MSPT Ring Buffer & Per-Subsystem Debug Tick Profiler
// ---------------------------------------------------------------------------

func (p *serverAntiCheatProfiler) recordTickDuration(d time.Duration) {
	if p == nil {
		return
	}
	ns := d.Nanoseconds()
	if ns < 0 {
		ns = 0
	}
	idx := p.tickCount.Add(1) - 1
	p.tickDurations[idx%MSPTWindowSize].Store(ns)
}

func (p *serverAntiCheatProfiler) recordTickPhases(order []string, phases TickPhaseDurations) {
	if p == nil {
		return
	}
	orderCopy := append([]string(nil), order...)
	p.phaseMu.Lock()
	p.lastPhaseOrder = orderCopy
	p.lastPhases = phases
	p.phaseMu.Unlock()
}

func (p *serverAntiCheatProfiler) recordTickOverload(skipped int64) {
	if p == nil {
		return
	}
	p.overloadWarnings.Add(1)
	p.skippedTicks.Add(skipped)
}

func (p *serverAntiCheatProfiler) snapshotMetrics() TickMetricsSnapshot {
	if p == nil {
		return TickMetricsSnapshot{TPS: 20.0}
	}
	total := p.tickCount.Load()
	n := int(total)
	if n > MSPTWindowSize {
		n = MSPTWindowSize
	}
	var buf [MSPTWindowSize]int64
	var sum int64
	for i := 0; i < n; i++ {
		v := p.tickDurations[i].Load()
		buf[i] = v
		sum += v
	}

	p.phaseMu.RLock()
	lastOrder := append([]string(nil), p.lastPhaseOrder...)
	lastPhases := p.lastPhases
	p.phaseMu.RUnlock()

	snap := TickMetricsSnapshot{
		TotalTicks:       int64(total),
		TPS:              20.0,
		OverloadWarnings: p.overloadWarnings.Load(),
		SkippedTicks:     p.skippedTicks.Load(),
		LastPhaseOrder:   lastOrder,
		LastPhases:       lastPhases,
	}
	if n == 0 {
		return snap
	}

	// Insertion sort on stack buffer (n <= 100, zero allocations).
	for i := 1; i < n; i++ {
		v := buf[i]
		j := i - 1
		for j >= 0 && buf[j] > v {
			buf[j+1] = buf[j]
			j--
		}
		buf[j+1] = v
	}

	avgMS := float64(sum) / float64(n) / 1e6
	snap.AverageMSPT = avgMS
	snap.MinMSPT = float64(buf[0]) / 1e6
	snap.MaxMSPT = float64(buf[n-1]) / 1e6
	snap.P50MSPT = float64(buf[(n-1)*50/100]) / 1e6
	snap.P95MSPT = float64(buf[(n-1)*95/100]) / 1e6
	snap.P99MSPT = float64(buf[(n-1)*99/100]) / 1e6
	if avgMS > 50.0 {
		snap.TPS = 1000.0 / avgMS
	} else {
		snap.TPS = 20.0
	}
	return snap
}

func (p *serverAntiCheatProfiler) recordSubsystem(sub TickSubsystem, d time.Duration) {
	if p == nil || sub < 0 || sub >= tickSubsystemCount {
		return
	}
	ns := d.Nanoseconds()
	if ns < 0 {
		ns = 0
	}
	p.subNanos[sub].Add(ns)
	p.subCalls[sub].Add(1)
}

// RecordTickDuration records a completed server tick duration into the rolling
// 100-tick MSPT ring buffer.
func (s *Server) RecordTickDuration(d time.Duration) {
	if s == nil {
		return
	}
	s.antiCheatProfiler().recordTickDuration(d)
}

// RecordProfilerSubsystem records a subsystem duration sample when the debug
// profiler is active. It is a single atomic-load no-op when stopped.
func (s *Server) RecordProfilerSubsystem(sub TickSubsystem, d time.Duration) {
	if s == nil {
		return
	}
	p := s.antiCheatProfiler()
	if !p.debugActive.Load() {
		return
	}
	p.recordSubsystem(sub, d)
}

// MSPTStats returns rolling min/mean/p95/max MSPT and estimated TPS over the
// last up to 100 recorded ticks.
func (s *Server) MSPTStats() TickMSPTStats {
	targetTPS := 20.0
	if s != nil {
		if r, _, _, _ := s.TickState(); r > 0 {
			targetTPS = float64(r)
		}
	}
	if s == nil {
		return TickMSPTStats{EstimatedTPS: targetTPS}
	}
	p := s.antiCheatProfiler()
	total := p.tickCount.Load()
	if total == 0 {
		return TickMSPTStats{EstimatedTPS: targetTPS}
	}
	n := int(total)
	if n > MSPTWindowSize {
		n = MSPTWindowSize
	}
	var buf [MSPTWindowSize]int64
	var sum int64
	for i := 0; i < n; i++ {
		v := p.tickDurations[i].Load()
		buf[i] = v
		sum += v
	}
	// Insertion sort on stack buffer (n <= 100, zero allocations).
	for i := 1; i < n; i++ {
		v := buf[i]
		j := i - 1
		for j >= 0 && buf[j] > v {
			buf[j+1] = buf[j]
			j--
		}
		buf[j+1] = v
	}
	minMS := float64(buf[0]) / 1e6
	maxMS := float64(buf[n-1]) / 1e6
	meanMS := float64(sum) / float64(n) / 1e6
	p95Idx := int(math.Ceil(0.95*float64(n))) - 1
	if p95Idx < 0 {
		p95Idx = 0
	}
	if p95Idx >= n {
		p95Idx = n - 1
	}
	p95MS := float64(buf[p95Idx]) / 1e6

	tps := targetTPS
	tickBudgetMS := 1000.0 / targetTPS
	if meanMS > tickBudgetMS && meanMS > 0 {
		tps = 1000.0 / meanMS
	}
	return TickMSPTStats{
		Samples:      n,
		MinMSPT:      minMS,
		MeanMSPT:     meanMS,
		P95MSPT:      p95MS,
		MaxMSPT:      maxMS,
		EstimatedTPS: tps,
	}
}

// IsDebugProfilerRunning reports whether a /debug profiling session is active.
func (s *Server) IsDebugProfilerRunning() bool {
	if s == nil {
		return false
	}
	return s.antiCheatProfiler().debugActive.Load()
}

// StartDebugProfiler begins a detailed per-subsystem tick profiling session.
// Returns false if a profiling session is already running.
func (s *Server) StartDebugProfiler() bool {
	if s == nil {
		return false
	}
	p := s.antiCheatProfiler()
	p.debugMu.Lock()
	defer p.debugMu.Unlock()
	if p.debugActive.Load() {
		return false
	}
	for i := 0; i < int(tickSubsystemCount); i++ {
		p.subNanos[i].Store(0)
		p.subCalls[i].Store(0)
	}
	p.debugTicks.Store(0)
	p.debugStartedAt = time.Now()
	p.debugActive.Store(true)
	return true
}

// StopDebugProfiler ends the active profiling session and returns the
// per-subsystem timing breakdown. Returns (zero, false) if not running.
func (s *Server) StopDebugProfiler() (DebugProfileReport, bool) {
	if s == nil {
		return DebugProfileReport{}, false
	}
	p := s.antiCheatProfiler()
	p.debugMu.Lock()
	defer p.debugMu.Unlock()
	if !p.debugActive.Swap(false) {
		return DebugProfileReport{}, false
	}
	stoppedAt := time.Now()
	elapsed := stoppedAt.Sub(p.debugStartedAt)
	if elapsed < 0 {
		elapsed = 0
	}
	ticks := p.debugTicks.Load()

	var totalSubNanos int64
	var rawNanos [tickSubsystemCount]int64
	var rawCalls [tickSubsystemCount]int64
	for i := 0; i < int(tickSubsystemCount); i++ {
		rawNanos[i] = p.subNanos[i].Load()
		rawCalls[i] = p.subCalls[i].Load()
		totalSubNanos += rawNanos[i]
	}

	subs := make([]DebugSubsystemStats, 0, tickSubsystemCount)
	byName := make(map[string]DebugSubsystemStats, tickSubsystemCount)
	denomTicks := ticks
	if denomTicks <= 0 {
		denomTicks = 1
	}
	for i := 0; i < int(tickSubsystemCount); i++ {
		name := tickSubsystemNames[i]
		dur := time.Duration(rawNanos[i])
		meanMS := float64(rawNanos[i]) / float64(denomTicks) / 1e6
		pct := 0.0
		if totalSubNanos > 0 {
			pct = float64(rawNanos[i]) * 100.0 / float64(totalSubNanos)
		}
		entry := DebugSubsystemStats{
			Name:      name,
			TotalTime: dur,
			Calls:     rawCalls[i],
			MeanMSPT:  meanMS,
			Percent:   pct,
		}
		subs = append(subs, entry)
		byName[name] = entry
	}
	sort.Slice(subs, func(i, j int) bool {
		if subs[i].TotalTime != subs[j].TotalTime {
			return subs[i].TotalTime > subs[j].TotalTime
		}
		return subs[i].Name < subs[j].Name
	})

	effTPS := 0.0
	if sec := elapsed.Seconds(); sec > 0 && ticks > 0 {
		effTPS = float64(ticks) / sec
	}

	return DebugProfileReport{
		StartedAt:    p.debugStartedAt,
		StoppedAt:    stoppedAt,
		Elapsed:      elapsed,
		Ticks:        ticks,
		EffectiveTPS: effTPS,
		Subsystems:   subs,
		ByName:       byName,
	}, true
}

// LoadedChunkCount returns the total number of currently cached/loaded chunks
// across the server's active dimensions without lazily creating unused dimensions.
func (s *Server) LoadedChunkCount() int {
	if s == nil {
		return 0
	}
	if v, ok := serverDimensions.Load(s); ok {
		ds := v.(*serverDimensionState)
		ds.mu.Lock()
		caches := make([]*world.Cache, 0, len(ds.caches))
		for _, c := range ds.caches {
			if c != nil {
				caches = append(caches, c)
			}
		}
		ds.mu.Unlock()
		total := 0
		for _, c := range caches {
			total += c.Stats().Chunks
		}
		return total
	}
	if s.chunks != nil {
		return s.chunks.Stats().Chunks
	}
	return 0
}
